package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/model"
)

// An unknown environment is not evidence of deletion: this node may have been
// reassigned, or the control plane restored to an older database snapshot.
func (db *DB) CleanupTargets(ctx context.Context, node string, ids []string, cutoff time.Time) ([]model.CleanupTarget, error) {
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT e.tenant_id,e.project_id,e.id,COALESCE(s.spec->>'volumePath','')<>''
		FROM environments e JOIN environment_specs s ON s.environment_id=e.id AND s.revision=e.revision
		JOIN nodes n ON n.id=e.node_id
		WHERE e.node_id=$1 AND e.id=ANY($2::text[]) AND n.status='READY' AND n.last_heartbeat_at>$3
		AND e.desired_state='DELETED' AND e.phase='DELETED' AND e.deleted_at<now()-interval '1 hour'
		AND e.revision=e.observed_revision AND EXISTS(SELECT 1 FROM operations o WHERE o.environment_id=e.id
			AND o.operation_type='DELETE_ENVIRONMENT' AND o.status='SUCCEEDED' AND o.target_revision=e.revision)
		AND NOT EXISTS(SELECT 1 FROM resource_reservations r WHERE r.environment_id=e.id AND r.state IN ('ACTIVE','HELD'))
		AND NOT EXISTS(SELECT 1 FROM operations o WHERE o.environment_id=e.id AND o.status IN ('QUEUED','RUNNING'))
		AND NOT EXISTS(SELECT 1 FROM tool_jobs j WHERE j.environment_id=e.id AND j.finished_at IS NULL)
		FOR UPDATE OF e SKIP LOCKED`, node, ids, cutoff)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		Tenant, Project, ID string
		Volume              bool
	}
	candidates, err := pgx.CollectRows(rows, pgx.RowToStructByPos[candidate])
	if err != nil {
		return nil, err
	}
	targets := make([]model.CleanupTarget, 0, len(candidates))
	for _, e := range candidates {
		if err := db.CreateAuditLog(ctx, tx, &AuditLogEntry{TenantID: e.Tenant, ProjectID: e.Project, ActorID: node,
			ActorType: "agent", Action: "AUTHORIZE_ORPHAN_CLEANUP", ResourceType: "environment", ResourceID: e.ID}); err != nil {
			return nil, err
		}
		targets = append(targets, model.CleanupTarget{EnvironmentID: e.ID, Volume: e.Volume})
	}
	return targets, tx.Commit(ctx)
}
