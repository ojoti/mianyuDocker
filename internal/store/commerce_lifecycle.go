package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

func (db *DB) ReconcileCommerce(ctx context.Context, allowPublicPorts bool) error {
	if _, err := db.Pool.Exec(ctx, `DELETE FROM commerce_access WHERE expires_at<=clock_timestamp()`); err != nil {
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
	var phase, reason string
	var purge, resume bool
	// Only resume a previously running, system-paused order. Expired leases
	// cannot be reclaimed by the normal worker once the order has expired.
	err = tx.QueryRow(ctx, `SELECT e.tenant_id,e.project_id,e.id,e.phase,s.suspension,s.purge_at<=now(),s.resume_when_active
		FROM commerce_status s JOIN environments e ON e.id=s.environment_id
		WHERE e.desired_state<>'DELETED'
		AND NOT EXISTS (SELECT 1 FROM tool_jobs j WHERE j.environment_id=e.id AND j.status='RUNNING' AND j.deadline>now())
		AND (
			s.purge_at<=now()
			OR (s.suspension<>'' AND e.phase='RUNNING')
			OR (s.suspension<>'' AND e.phase='FAILED' AND e.node_id IS NOT NULL AND e.updated_at<now()-interval '5 minutes')
			OR (s.suspension='EXPIRED' AND e.phase IN ('PROVISIONING','UPDATING','STOPPING','PULLING_IMAGE')
				AND EXISTS(SELECT 1 FROM operations o WHERE o.environment_id=e.id AND o.operation_type NOT IN ('STOP_ENVIRONMENT','CREATE_ENVIRONMENT')
					AND (o.status='QUEUED' OR (o.status='RUNNING' AND o.lease_expires_at<now()))))
			OR (s.suspension='' AND s.resume_when_active AND e.phase='STOPPED'
				AND ($1 OR NOT EXISTS(SELECT 1 FROM environment_specs es WHERE es.environment_id=e.id AND es.revision=e.revision
					AND es.spec->'ports' @> '[{"exposure":"PUBLIC"}]'::jsonb))))
		ORDER BY s.purge_at,e.id LIMIT 1 FOR UPDATE OF e SKIP LOCKED`, allowPublicPorts).
		Scan(&c.Tenant, &c.Project, &c.EnvironmentID, &phase, &reason, &purge, &resume)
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
			if _, err = tx.Exec(ctx, `UPDATE operations SET status='CANCELED',finished_at=clock_timestamp()
				WHERE environment_id=$1 AND (status='QUEUED' OR (status='RUNNING' AND lease_expires_at<now()))`, c.EnvironmentID); err != nil {
				return false, err
			}
		}
		if !resume {
			if _, err = tx.Exec(ctx, `UPDATE commerce_orders o SET resume_when_active=true FROM environments e
				WHERE o.environment_id=e.id AND e.id=$1 AND e.desired_state='RUNNING' AND e.observed_revision>0`, c.EnvironmentID); err != nil {
				return false, err
			}
		}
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
