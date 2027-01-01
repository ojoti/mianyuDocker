package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

// operations is the durable queue. Always lock the environment before changing
// its operation, including when replacing an expired lease.
func (db *DB) LeaseTask(ctx context.Context, node string, cutoff time.Time) (*model.AgentTask, error) {
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	t := model.AgentTask{NodeID: node, LeaseToken: identity.New("lease")}
	var action string
	var grace *int
	err = tx.QueryRow(ctx, `SELECT o.id,o.environment_id,o.operation_type,o.target_revision,s.spec,o.created_at,o.grace_seconds,e.desired_state
		FROM operations o JOIN environments e ON e.id=o.environment_id AND e.revision=o.target_revision
		JOIN nodes n ON n.id=e.node_id JOIN environment_specs s ON s.environment_id=e.id AND s.revision=e.revision
		WHERE n.id=$1 AND n.status IN ('READY','DRAINING') AND n.last_heartbeat_at>$2
		AND (e.expires_at>clock_timestamp() OR o.operation_type IN ('DELETE_ENVIRONMENT','STOP_ENVIRONMENT'))
		AND ((o.status='QUEUED' AND o.available_at<=clock_timestamp()) OR
			(o.status='RUNNING' AND o.lease_expires_at<clock_timestamp()))
		ORDER BY o.available_at,o.id LIMIT 1 FOR UPDATE OF e SKIP LOCKED`, node, cutoff).
		Scan(&t.ID, &t.EnvironmentID, &action, &t.Revision, &t.Spec, &t.CreatedAt, &grace, &t.DesiredState)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t.OperationID = t.ID
	t.Action = strings.TrimSuffix(action, "_ENVIRONMENT")
	if grace != nil {
		t.Spec.Lifecycle.StopGracePeriodSeconds = *grace
	}
	tag, err := tx.Exec(ctx, `UPDATE operations SET status='RUNNING',lease_owner=$2,lease_token=$3,
		lease_expires_at=clock_timestamp()+interval '10 minutes',started_at=COALESCE(started_at,clock_timestamp()),
		attempt_count=attempt_count+1 WHERE id=$1 AND (status='QUEUED' OR (status='RUNNING' AND lease_expires_at<clock_timestamp()))`,
		t.ID, node, t.LeaseToken)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() != 1 {
		return nil, nil
	}
	if t.Action == "CREATE" {
		if err := db.ActivateReservation(ctx, tx, t.EnvironmentID); err != nil {
			return nil, err
		}
	}
	return &t, tx.Commit(ctx)
}

func (db *DB) ReportTask(ctx context.Context, node, id, token string, p *model.TaskProgress, result *model.TaskResult) error {
	if token == "" {
		return ErrConflict
	}
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	e, err := scanEnvironmentRow(tx.QueryRow(ctx, environmentSelect+` JOIN operations o ON o.environment_id=e.id
		WHERE e.node_id=$1 AND o.id=$2 AND o.lease_owner=$1 AND o.lease_token=$3 AND e.revision=o.target_revision FOR UPDATE OF e`, node, id, token))
	if err != nil {
		return err
	}
	var status, kind string
	var progress int
	var valid bool
	err = tx.QueryRow(ctx, `SELECT status,operation_type,progress,lease_expires_at>clock_timestamp()
		FROM operations WHERE id=$1 AND lease_token=$2 FOR UPDATE`, id, token).Scan(&status, &kind, &progress, &valid)
	if err != nil {
		return err
	}
	if result != nil && (status == "SUCCEEDED" || status == "FAILED") {
		return nil
	}
	if status != "RUNNING" || !valid {
		return ErrConflict
	}
	action := strings.TrimSuffix(kind, "_ENVIRONMENT")
	if p != nil {
		validPhase := map[string][]string{
			"CREATE": {model.PhasePullingImage, model.PhaseProvisioning}, "START": {model.PhaseProvisioning},
			"RESTART": {model.PhaseStopping, model.PhaseProvisioning}, "STOP": {model.PhaseStopping},
			"UPDATE": {model.PhaseUpdating}, "DELETE": {model.PhaseDeleting},
			"REINSTALL": {model.PhaseUpdating, model.PhasePullingImage, model.PhaseProvisioning}, "PORTS": {model.PhaseUpdating, model.PhaseProvisioning},
		}
		allowed := false
		for _, phase := range validPhase[action] {
			if p.Phase == phase {
				allowed = true
			}
		}
		if !allowed || p.Progress < 0 || p.Progress >= 100 {
			return ErrInvalid
		}
		if p.Progress <= progress {
			return nil
		}
		if _, err = tx.Exec(ctx, `UPDATE operations SET progress=$2,lease_expires_at=clock_timestamp()+interval '10 minutes' WHERE id=$1`, id, p.Progress); err != nil {
			return err
		}
		if p.Phase != e.Status.Phase {
			err = db.transition(ctx, tx, e, id, p.Phase, "", "")
		}
	} else {
		err = db.finish(ctx, tx, e, id, action, *result)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (db *DB) finish(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, id, action string, r model.TaskResult) error {
	status, phase := model.OperationSucceeded, r.Phase
	var failure model.OperationError
	if r.Success {
		if phase != e.Status.DesiredState {
			return ErrConflict
		}
		if action == "UPDATE" {
			if err := resize(ctx, tx, e, true); err != nil {
				return err
			}
		}
		if phase == model.PhaseDeleted {
			if err := db.ReleaseReservation(ctx, tx, e.ID); err != nil {
				return err
			}
		}
		if r.Endpoints == nil || phase != model.PhaseRunning {
			r.Endpoints = []model.Endpoint{}
		}
		if _, err := tx.Exec(ctx, `UPDATE environments SET observed_revision=revision,endpoints=$2,
			started_at=CASE WHEN $3='RUNNING' AND ($4<>'UPDATE' OR started_at IS NULL) THEN clock_timestamp() ELSE started_at END,
			stopped_at=CASE WHEN $3='STOPPED' THEN clock_timestamp() ELSE NULL END,
			deleted_at=CASE WHEN $3='DELETED' THEN clock_timestamp() ELSE NULL END WHERE id=$1`, e.ID, r.Endpoints, phase, action); err != nil {
			return err
		}
	} else {
		status, phase = model.OperationFailed, model.PhaseFailed
		failure = model.OperationError{Code: "RUNTIME_ERROR", Message: "runtime operation failed"}
		if r.Error != nil {
			failure = *r.Error
		}
		if action == "CREATE" {
			if r.Cleaned {
				if err := db.ReleaseReservation(ctx, tx, e.ID); err != nil {
					return err
				}
				e.Status.NodeID = ""
			} else {
				failure.Retryable = false
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE operations SET status=$2,progress=CASE WHEN $2='SUCCEEDED' THEN 100 ELSE progress END,
		error_code=NULLIF($3,''),error_message=NULLIF($4,''),error_retryable=$5,finished_at=clock_timestamp()
		WHERE id=$1`, id, status, failure.Code, failure.Message, failure.Retryable); err != nil {
		return err
	}
	return db.transition(ctx, tx, e, id, phase, failure.Code, failure.Message)
}

func (db *DB) Reconcile(ctx context.Context, offlineAfter time.Duration, public ...bool) error {
	if err := db.MarkNodesOffline(ctx, time.Now().Add(-offlineAfter)); err != nil {
		return err
	}
	if err := db.ReconcileCommerce(ctx, len(public) > 0 && public[0]); err != nil {
		return err
	}
	if _, err := db.Pool.Exec(ctx, `DELETE FROM idempotency_records WHERE expires_at<=clock_timestamp()`); err != nil {
		return err
	}
	for i := 0; i < 50; i++ {
		found, err := db.reclaim(ctx)
		if err != nil || !found {
			return err
		}
	}
	return nil
}

func (db *DB) reclaim(ctx context.Context) (bool, error) {
	tx, err := db.BeginTx(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	e, err := scanEnvironmentRow(tx.QueryRow(ctx, environmentSelect+`
		WHERE e.deleted_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM tool_jobs j WHERE j.environment_id=e.id AND j.status='RUNNING' AND j.deadline>now())
			AND (
			(e.expires_at<=clock_timestamp() AND e.desired_state<>'DELETED' AND NOT EXISTS(SELECT 1 FROM commerce_orders co WHERE co.environment_id=e.id)) OR
			(e.desired_state='DELETED' AND e.phase='FAILED' AND e.updated_at<clock_timestamp()-interval '5 minutes') OR
			EXISTS(SELECT 1 FROM resource_reservations r WHERE r.environment_id=e.id AND r.state='HELD'
				AND r.lease_expires_at<=clock_timestamp() AND e.desired_state<>'DELETED'))
		ORDER BY e.expires_at LIMIT 1 FOR UPDATE OF e SKIP LOCKED`))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if e.Status.DesiredState == model.DesiredDeleted || !e.Status.ExpiresAt.After(time.Now()) {
		_, err = db.enqueue(ctx, tx, Command{Tenant: e.TenantID, Project: e.ProjectID, EnvironmentID: e.ID, Action: "DELETE_ENVIRONMENT", Actor: "ttl-controller"})
	} else {
		var id string
		err = tx.QueryRow(ctx, `SELECT id FROM operations WHERE environment_id=$1 AND status='QUEUED' AND operation_type='CREATE_ENVIRONMENT'`, e.ID).Scan(&id)
		if err == nil {
			err = db.finish(ctx, tx, e, id, "CREATE", model.TaskResult{Cleaned: true, Error: &model.OperationError{Code: "CAPACITY_UNAVAILABLE", Message: "node did not accept task", Retryable: true}})
		}
	}
	if err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
