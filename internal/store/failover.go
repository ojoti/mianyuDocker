package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const pendingCreate = `
	JOIN operations o ON o.environment_id=e.id AND o.target_revision=e.revision
	JOIN resource_reservations r ON r.environment_id=e.id AND r.node_id=e.node_id
	JOIN nodes n ON n.id=e.node_id
	WHERE o.operation_type='CREATE_ENVIRONMENT' AND o.status='QUEUED' AND o.retried_operation_id IS NULL
		AND o.attempt_count=0 AND o.started_at IS NULL AND o.lease_owner IS NULL
		AND o.lease_token IS NULL AND o.lease_expires_at IS NULL AND o.available_at<=clock_timestamp()
		AND r.state='HELD' AND r.accepted_at IS NULL AND r.lease_expires_at>clock_timestamp()
		AND e.phase='PENDING' AND e.desired_state='RUNNING' AND e.revision=1 AND e.observed_revision=0
		AND e.started_at IS NULL AND e.deleted_at IS NULL AND e.expires_at>clock_timestamp()
		AND COALESCE(s.spec->>'nodeId','')=''
		AND n.status='UNREACHABLE' AND (n.last_heartbeat_at IS NULL OR n.last_heartbeat_at<$1)
		AND NOT EXISTS(SELECT 1 FROM environment_copies c WHERE c.target_id=e.id OR c.source_id=e.id)
		AND NOT EXISTS(SELECT 1 FROM commerce_orders co WHERE co.environment_id=e.id)`

// Advance even past jobs we cannot place. Each scheduler has its own cursor;
// no delay, retry count or lease metadata is written to the actual queue.
func (db *DB) ReassignPendingCreates(ctx context.Context, agentID string, offlineAfter time.Duration, allowPublic bool, cursor string) (string, error) {
	const batch = 16
	cutoff := time.Now().Add(-offlineAfter)
	rows, err := db.Pool.Query(ctx, `SELECT o.id FROM environments e
		JOIN environment_specs s ON s.environment_id=e.id AND s.revision=e.revision`+pendingCreate+`
		AND o.id>$2 ORDER BY o.id LIMIT $3`, cutoff, cursor, batch)
	if err != nil {
		return cursor, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return cursor, err
	}
	for _, id := range ids {
		if err := db.reassignCreate(ctx, id, agentID, cutoff, offlineAfter, allowPublic); err != nil {
			return id, err
		}
	}
	if len(ids) < batch {
		return "", nil
	}
	return ids[len(ids)-1], nil
}

func (db *DB) reassignCreate(ctx context.Context, id, agentID string, cutoff time.Time, offlineAfter time.Duration, allowPublic bool) error {
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Follow Submit's project-before-environment lock order. The second
	// query revalidates the lease and heartbeat while holding their row locks.
	var deadline time.Time
	err = tx.QueryRow(ctx, `SELECT r.lease_expires_at FROM projects p
		JOIN tenants t ON t.id=p.tenant_id
		JOIN operations o ON o.tenant_id=p.tenant_id AND o.project_id=p.id
		JOIN resource_reservations r ON r.environment_id=o.environment_id AND r.state='HELD'
		WHERE o.id=$1 AND p.status='ACTIVE' AND t.status='ACTIVE' FOR UPDATE OF p SKIP LOCKED`, id).Scan(&deadline)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	e, err := scanEnvironmentRow(tx.QueryRow(ctx, environmentSelect+pendingCreate+`
		AND o.id=$2 FOR UPDATE OF e,o,r,n SKIP LOCKED`, cutoff, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !allowPublic {
		for _, port := range e.Spec.Ports {
			if port.Exposure == "PUBLIC" {
				return nil
			}
		}
	}
	old := e.Status.NodeID
	if err := db.ReleaseReservation(ctx, tx, e.ID); err != nil {
		return err
	}
	if err := db.assign(ctx, tx, e, agentID, offlineAfter, false); err != nil {
		if errors.Is(err, ErrCapacity) || errors.Is(err, ErrCapability) || errors.Is(err, ErrQuota) {
			return nil
		}
		return err
	}
	// Reassignment must not reset the original five-minute queue deadline.
	tag, err := tx.Exec(ctx, `UPDATE resource_reservations SET lease_expires_at=LEAST(lease_expires_at,$2)
		WHERE environment_id=$1 AND state='HELD' AND LEAST($2::timestamptz,$3::timestamptz)>clock_timestamp()`,
		e.ID, deadline, e.Status.ExpiresAt)
	if err != nil || tag.RowsAffected() != 1 {
		return err
	}
	if err := db.transition(ctx, tx, e, id, e.Status.Phase, "NODE_REASSIGNED", "unclaimed creation reassigned after node outage"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_logs(tenant_id,project_id,actor_type,actor_id,action,
		resource_type,resource_id,request_id,before_data,after_data,metadata)
		SELECT tenant_id,project_id,'system','scheduler','REASSIGN_PENDING_CREATE','environment',
			environment_id,request_id,jsonb_build_object('nodeId',$2::text),jsonb_build_object('nodeId',$3::text),
			jsonb_build_object('operationId',id) FROM operations WHERE id=$1`, id, old, e.Status.NodeID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
