package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/model"
)

func (db *DB) ReconcileCommerce(ctx context.Context, allowPublicPorts bool) error {
	if _, err := db.Pool.Exec(ctx, `DELETE FROM commerce_access WHERE expires_at<=clock_timestamp()`); err != nil {
		return err
	}
	if _, err := db.Pool.Exec(ctx, `WITH sent AS (
		INSERT INTO commerce_notices(environment_id,code,period)
		SELECT s.environment_id,c.code,c.period FROM commerce_status s
		CROSS JOIN LATERAL (VALUES
			('ORDER_EXPIRING',s.expires_at,s.expires_at>now() AND s.expires_at<=now()+interval '3 days'),
			('TRAFFIC_80',date_trunc('month',now(),'UTC'),s.limit_gib>0 AND s.rx_bytes::numeric+s.tx_bytes>=s.limit_gib*1073741824*0.8)
		) c(code,period,send)
		WHERE s.desired_state<>'DELETED' AND s.node_id IS NOT NULL AND c.send
			AND NOT EXISTS (SELECT 1 FROM commerce_notices n WHERE n.environment_id=s.environment_id AND n.code=c.code AND n.period=c.period)
		LIMIT 100 ON CONFLICT DO NOTHING RETURNING environment_id,code)
		INSERT INTO fleet_alerts(environment_id,node_id,code)
		SELECT s.environment_id,e.node_id,s.code FROM sent s JOIN environments e ON e.id=s.environment_id`); err != nil {
		return err
	}
	for range 50 {
		changed, err := db.reconcileOrder(ctx, allowPublicPorts)
		if err != nil || !changed {
			return err
		}
	}
	return nil
}

func (db *DB) reconcileOrder(ctx context.Context, allowPublicPorts bool) (bool, error) {
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	c := Command{Actor: "commerce-controller", AllowPublicPorts: allowPublicPorts}
	var phase, reason, replay string
	var purge, resume bool
	// A stop is not a spec confirmation. Reapply interrupted work on the same
	// revision before resuming; a manually stopped order must stay stopped.
	err = tx.QueryRow(ctx, `SELECT e.tenant_id,e.project_id,e.id,e.phase,s.suspension,s.purge_at<=now(),s.resume_when_active,
			CASE WHEN s.pending_revision=e.revision THEN 'UPDATE_ENVIRONMENT' ELSE coalesce(interrupted.operation_type,'') END
		FROM commerce_status s JOIN environments e ON e.id=s.environment_id
		LEFT JOIN LATERAL (
			SELECT o.operation_type,o.status,o.error_code FROM operations o WHERE o.environment_id=e.id AND o.target_revision=e.revision
			AND o.operation_type IN ('CREATE_ENVIRONMENT','REINSTALL_ENVIRONMENT','PORTS_ENVIRONMENT')
			ORDER BY o.created_at DESC,o.id DESC LIMIT 1
		) interrupted ON e.observed_revision<e.revision AND e.phase='STOPPED'
			AND interrupted.status='CANCELED' AND interrupted.error_code='ORDER_SUSPENDED'
		WHERE e.desired_state<>'DELETED'
		AND NOT EXISTS (SELECT 1 FROM tool_jobs j WHERE j.environment_id=e.id AND j.status='RUNNING' AND j.deadline>now())
		AND (
			s.purge_at<=now()
			OR (s.suspension<>'' AND e.phase='RUNNING')
			OR (s.suspension<>'' AND e.phase='FAILED' AND e.node_id IS NOT NULL AND e.updated_at<now()-interval '5 minutes')
			OR (s.suspension<>'' AND e.phase IN ('PENDING','PROVISIONING','UPDATING','STOPPING','PULLING_IMAGE')
				AND EXISTS(SELECT 1 FROM operations o WHERE o.environment_id=e.id AND o.operation_type<>'STOP_ENVIRONMENT'
					AND ((o.status='QUEUED' AND o.operation_type<>'CREATE_ENVIRONMENT') OR (o.status='RUNNING' AND o.lease_expires_at<now()))))
			OR (s.suspension='' AND s.pending_revision=e.revision AND e.phase IN ('STOPPED','RUNNING'))
			OR (s.suspension='' AND e.phase='STOPPED'
				AND (interrupted.operation_type IS NOT NULL OR (s.resume_when_active AND e.observed_revision=e.revision))
				AND ($1 OR NOT EXISTS(SELECT 1 FROM environment_specs es WHERE es.environment_id=e.id AND es.revision=e.revision
					AND es.spec->'ports' @> '[{"exposure":"PUBLIC"}]'::jsonb))))
		ORDER BY s.purge_at,e.id LIMIT 1 FOR UPDATE OF e SKIP LOCKED`, allowPublicPorts).
		Scan(&c.Tenant, &c.Project, &c.EnvironmentID, &phase, &reason, &purge, &resume, &replay)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The view joins environments through a second alias. Recheck the policy
	// under the row lock in case a renewal committed during candidate selection.
	var currentReason string
	var currentPurge bool
	err = tx.QueryRow(ctx, `SELECT suspension,purge_at<=now() FROM commerce_status WHERE environment_id=$1`, c.EnvironmentID).
		Scan(&currentReason, &currentPurge)
	if err != nil {
		return false, err
	}
	if currentReason != reason || currentPurge != purge {
		return true, nil
	}
	switch {
	case purge:
		c.Action = "DELETE_ENVIRONMENT"
	case reason != "":
		c.Action = "STOP_ENVIRONMENT"
		c.commerceStop = true
		if phase != model.PhaseRunning && phase != model.PhaseFailed {
			tag, err := tx.Exec(ctx, `UPDATE operations SET status='CANCELED',finished_at=clock_timestamp(),error_code='ORDER_SUSPENDED'
				WHERE environment_id=$1 AND operation_type<>'STOP_ENVIRONMENT'
				AND ((status='QUEUED' AND operation_type<>'CREATE_ENVIRONMENT') OR (status='RUNNING' AND lease_expires_at<now()))`, c.EnvironmentID)
			if err != nil {
				return false, err
			}
			if tag.RowsAffected() == 0 {
				return true, nil
			}
		}
		if !resume {
			if _, err = tx.Exec(ctx, `UPDATE commerce_orders o SET resume_when_active=true FROM environments e
				WHERE o.environment_id=e.id AND e.id=$1 AND e.desired_state='RUNNING' AND e.observed_revision>0`, c.EnvironmentID); err != nil {
				return false, err
			}
		}
	case replay != "":
		c.Action = replay
		c.commerceResize = replay == "UPDATE_ENVIRONMENT"
		c.commerceReplay = true
	default:
		c.Action = "START_ENVIRONMENT"
	}
	if _, err = db.enqueue(ctx, tx, c); err != nil {
		if errors.Is(err, ErrConflict) {
			return false, nil
		}
		return false, err
	}
	return true, tx.Commit(ctx)
}
