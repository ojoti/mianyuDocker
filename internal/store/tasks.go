package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
)

// Apply the same policy when choosing work and when issuing the token. The
// second statement gets a fresh snapshot after locking the environment.
const leaseAllowed = `(o.operation_type IN ('DELETE_ENVIRONMENT','STOP_ENVIRONMENT') OR (
	e.expires_at>clock_timestamp()
	AND NOT EXISTS (SELECT 1 FROM commerce_status cs WHERE cs.environment_id=e.id AND cs.suspension<>'')
	AND NOT EXISTS (SELECT 1 FROM resource_reservations rr WHERE rr.environment_id=e.id
		AND rr.state='HELD' AND rr.lease_expires_at<=clock_timestamp())))`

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
	var attempts int
	var order bool
	err = tx.QueryRow(ctx, `SELECT o.id,o.environment_id,o.operation_type,o.target_revision,s.spec,o.created_at,o.grace_seconds,e.desired_state,
			o.attempt_count,EXISTS(SELECT 1 FROM commerce_orders co WHERE co.environment_id=e.id)
		FROM operations o JOIN environments e ON e.id=o.environment_id AND e.revision=o.target_revision
		JOIN nodes n ON n.id=e.node_id JOIN environment_specs s ON s.environment_id=e.id AND s.revision=e.revision
		WHERE n.id=$1 AND n.status IN ('READY','DRAINING') AND n.last_heartbeat_at>$2
		AND `+leaseAllowed+`
		AND ((o.status='QUEUED' AND o.available_at<=clock_timestamp()) OR
			(o.status='RUNNING' AND o.lease_expires_at<clock_timestamp()))
		ORDER BY o.available_at,o.id LIMIT 1 FOR UPDATE OF e SKIP LOCKED`, node, cutoff).
		Scan(&t.ID, &t.EnvironmentID, &action, &t.Revision, &t.Spec, &t.CreatedAt, &grace, &t.DesiredState, &attempts, &order)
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
	if order && t.Action != "STOP" && t.Action != "DELETE" {
		// These policy rows can change without locking the environment. Never
		// wait on a concurrent adjustment that takes the project lock first.
		var enabled bool
		err = tx.QueryRow(ctx, `SELECT c.enabled AND p.status='ACTIVE' AND a.status='ACTIVE'
			FROM commerce_orders co JOIN commerce_customers c ON (c.tenant_id,c.project_id,c.id)=(co.tenant_id,co.project_id,co.customer_id)
			JOIN projects p ON (p.tenant_id,p.id)=(co.tenant_id,co.project_id)
			JOIN tenants a ON a.id=co.tenant_id WHERE co.environment_id=$1
			FOR SHARE OF c,p,a SKIP LOCKED`, t.EnvironmentID).Scan(&enabled)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !enabled) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if t.Action == "UPDATE" && attempts >= 3 {
		e, err := scanEnvironmentRow(tx.QueryRow(ctx, environmentSelect+` WHERE e.id=$1`, t.EnvironmentID))
		if err != nil {
			return nil, err
		}
		tag, err := tx.Exec(ctx, `UPDATE operations SET lease_token=NULL WHERE id=$1 AND status='RUNNING'
			AND attempt_count>=3 AND lease_expires_at<clock_timestamp()`, t.ID)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() != 1 {
			return nil, nil
		}
		if err = db.finish(ctx, tx, e, t.ID, t.Action, model.TaskResult{Error: &model.OperationError{
			Code: "UPDATE_LEASE_EXHAUSTED", Message: "update result not confirmed after three leases", Retryable: true}}); err != nil {
			return nil, err
		}
		return nil, tx.Commit(ctx)
	}
	err = tx.QueryRow(ctx, `UPDATE operations o SET status='RUNNING',lease_owner=$2,lease_token=$3,
		lease_expires_at=clock_timestamp()+interval '10 minutes',started_at=COALESCE(o.started_at,clock_timestamp()),
		attempt_count=attempt_count+1 FROM environments e
		WHERE o.id=$1 AND e.id=o.environment_id AND e.revision=o.target_revision AND e.node_id=$2
		AND (o.status='QUEUED' OR (o.status='RUNNING' AND o.lease_expires_at<clock_timestamp()))
		AND `+leaseAllowed+` RETURNING o.attempt_count`, t.ID, node, t.LeaseToken).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if t.Action == "CREATE" {
		if err := attachRestore(ctx, tx, &t); err != nil {
			if !errors.Is(err, ErrConflict) {
				return nil, err
			}
			// A missing archive must never turn a restore into a blank deployment.
			e, err := scanEnvironmentRow(tx.QueryRow(ctx, environmentSelect+` WHERE e.id=$1`, t.EnvironmentID))
			if err != nil {
				return nil, err
			}
			// A previous lease may already have started the target and written data.
			if err = db.finish(ctx, tx, e, t.ID, t.Action, model.TaskResult{Cleaned: attempts == 1, Error: &model.OperationError{
				Code: "BACKUP_UNAVAILABLE", Message: "initial backup is unavailable"}}); err != nil {
				return nil, err
			}
			return nil, tx.Commit(ctx)
		}
		if err := db.ActivateReservation(ctx, tx, t.EnvironmentID); err != nil {
			return nil, err
		}
	}
	if t.Action == "PORTS" || t.Action == "REINSTALL" {
		// Even a stopped rebuild boots a candidate on the original volume.
		// Invalidate old migration snapshots before it can write or lose its lease.
		if t.DesiredState == model.DesiredStopped {
			if _, err := tx.Exec(ctx, `UPDATE environments SET stopped_at=clock_timestamp() WHERE id=$1`, t.EnvironmentID); err != nil {
				return nil, err
			}
		}
		t.PreviousSpec = &model.EnvironmentSpec{}
		if err := tx.QueryRow(ctx, `SELECT s.spec FROM environments e JOIN environment_specs s
			ON s.environment_id=e.id AND s.revision=e.observed_revision WHERE e.id=$1 AND e.observed_revision<e.revision`,
			t.EnvironmentID).Scan(t.PreviousSpec); err != nil {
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
		WHERE e.node_id=$1 AND o.id=$2 AND o.lease_owner=$1 AND o.lease_token=$3
		AND (e.revision=o.target_revision OR (o.status='FAILED' AND o.error_code='REBUILD_ROLLED_BACK')) FOR UPDATE OF e`, node, id, token))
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
	if action == "UPDATE" && r.Success && !r.RolledBack && r.Phase == model.PhaseStopped && e.Status.DesiredState == model.DesiredRunning {
		// A verified resource update does not prove the workload survived. Keep
		// the larger reservation and old contract until a retry confirms limits.
		r.Success = false
		r.Error = &model.OperationError{Code: "UPDATE_CONTAINER_EXITED", Message: "container exited during update; retry while stopped before starting", Retryable: true}
		e.Status.DesiredState = model.DesiredStopped
		if _, err := tx.Exec(ctx, `UPDATE environments SET stopped_at=clock_timestamp(),endpoints='[]'::jsonb WHERE id=$1`, e.ID); err != nil {
			return err
		}
	}
	status, phase := model.OperationSucceeded, r.Phase
	if action == "CREATE" {
		if err := finishCopy(ctx, tx, e.ID, r.Success); err != nil {
			return err
		}
	}
	var failure model.OperationError
	if r.RolledBack {
		if r.Success || (action != "PORTS" && action != "REINSTALL") || phase != e.Status.DesiredState ||
			(phase != model.PhaseRunning && phase != model.PhaseStopped) {
			return ErrInvalid
		}
		if err := confirmRollback(ctx, tx, e, r.Endpoints); err != nil {
			return err
		}
		status = model.OperationFailed
		failure = model.OperationError{Code: "REBUILD_ROLLED_BACK", Message: "rebuild failed; previous service restored"}
	} else if r.Success {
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
		if _, err := tx.Exec(ctx, `UPDATE environments SET
			observed_revision=CASE WHEN $4 IN ('START','RESTART','STOP') THEN observed_revision ELSE revision END,endpoints=$2,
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
		if action == "UPDATE" && (failure.Code == "UPDATE_CONTAINER_EXITED" || failure.Code == "UPDATE_LEASE_EXHAUSTED") {
			if _, err := tx.Exec(ctx, `INSERT INTO fleet_alerts(node_id,environment_id,code) VALUES($1,$2,$3)`,
				e.Status.NodeID, e.ID, failure.Code); err != nil {
				return err
			}
		}
		if action == "CREATE" {
			var copyTarget, priorLease bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM environment_copies WHERE target_id=$1),
				EXISTS(SELECT 1 FROM operations WHERE environment_id=$1 AND operation_type='CREATE_ENVIRONMENT'
					AND ((id=$2 AND attempt_count>1) OR (status='CANCELED' AND attempt_count>0)))`, e.ID, id).
				Scan(&copyTarget, &priorLease); err != nil {
				return err
			}
			if copyTarget {
				failure.Retryable = false
			}
			// A later agent cannot certify that an earlier, unacknowledged
			// CREATE has stopped using the volume or its reservation.
			if r.Cleaned && !priorLease {
				if err := db.ReleaseReservation(ctx, tx, e.ID); err != nil {
					return err
				}
				e.Status.NodeID = ""
			} else {
				failure.Retryable = false
				if _, err := tx.Exec(ctx, `INSERT INTO fleet_alerts(node_id,environment_id,code) VALUES($1,$2,'CREATE_RECONCILIATION_REQUIRED')`,
					e.Status.NodeID, e.ID); err != nil {
					return err
				}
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

// Keep the failed revision in history. Advancing the revision on rollback
// also invalidates both pre-rebuild and in-flight If-Match headers.
func confirmRollback(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, endpoints []model.Endpoint) error {
	if e.Status.ObservedRevision <= 0 || e.Status.ObservedRevision >= e.Revision {
		return ErrConflict
	}
	var restored model.EnvironmentSpec
	if err := tx.QueryRow(ctx, `SELECT spec FROM environment_specs WHERE environment_id=$1 AND revision=$2`,
		e.ID, e.Status.ObservedRevision).Scan(&restored); err != nil {
		return err
	}
	e.Spec = restored
	e.Revision++
	if err := insertSpec(ctx, tx, e, "rollback"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE fleet_port_leases SET pending_release=true WHERE environment_id=$1`, e.ID); err != nil {
		return err
	}
	for name, port := range restored.HostPorts {
		tag, err := tx.Exec(ctx, `UPDATE fleet_port_leases SET pending_release=false
			WHERE environment_id=$1 AND node_id=$2 AND port_name=$3 AND host_port=$4`, e.ID, e.Status.NodeID, name, port)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
	}
	if endpoints == nil || e.Status.DesiredState == model.DesiredStopped {
		endpoints = []model.Endpoint{}
	}
	// The fleet_confirm_ports trigger releases only the discarded candidate's leases.
	_, err := tx.Exec(ctx, `UPDATE environments SET revision=$2,observed_revision=$2,endpoints=$3,
		stopped_at=CASE WHEN desired_state='STOPPED' THEN clock_timestamp() ELSE NULL END WHERE id=$1`,
		e.ID, e.Revision, endpoints)
	return err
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
	if _, err := db.Pool.Exec(ctx, `DELETE FROM log_requests WHERE deadline<=clock_timestamp()`); err != nil {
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
			AND NOT EXISTS (SELECT 1 FROM environment_copies c WHERE c.source_id=e.id AND c.migrate AND c.finished_at IS NULL)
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
	if e.Status.DesiredState == model.DesiredDeleted || (e.OrderID == "" && !e.Status.ExpiresAt.After(time.Now())) {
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
