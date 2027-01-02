package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
)

const operationSelect = `SELECT o.id,o.tenant_id,o.project_id,o.environment_id,COALESCE(o.retried_operation_id,''),o.operation_type,
		o.status,o.progress,o.target_revision,COALESCE(o.error_code,''),COALESCE(o.error_message,''),o.error_retryable,
		o.created_at,o.started_at,o.finished_at,e.name FROM operations o JOIN environments e ON e.id=o.environment_id
		WHERE o.tenant_id=$1 AND o.project_id=$2`

func scanOperation(row scanner) (*model.Operation, error) {
	var o model.Operation
	var failure model.OperationError
	err := row.Scan(
		&o.ID, &o.TenantID, &o.ProjectID, &o.ResourceID, &o.RetriedOperationID, &o.Type, &o.Status, &o.Progress, &o.TargetRevision,
		&failure.Code, &failure.Message, &failure.Retryable, &o.CreatedAt, &o.StartedAt, &o.FinishedAt, &o.EnvironmentName)
	if failure.Code != "" {
		o.Error = &failure
	}
	return &o, err
}

func (db *DB) GetOperation(ctx context.Context, tenant, project, id string) (*model.Operation, error) {
	op, err := scanOperation(db.Pool.QueryRow(ctx, operationSelect+" AND o.id=$3", tenant, project, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return op, err
}

func (db *DB) ListOperations(ctx context.Context, tenant, project, environment, status, cursor string, limit int) ([]model.Operation, string, error) {
	var before *time.Time
	if cursor != "" {
		err := db.Pool.QueryRow(ctx, `SELECT created_at FROM operations WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, tenant, project, cursor).Scan(&before)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", ErrInvalid
		}
		if err != nil {
			return nil, "", err
		}
	}
	rows, err := db.Pool.Query(ctx, operationSelect+`
		AND ($3='' OR o.environment_id=$3) AND ($4='' OR o.status=$4)
		AND ($5::timestamptz IS NULL OR (o.created_at,o.id)<($5,$6))
		ORDER BY o.created_at DESC,o.id DESC LIMIT $7`, tenant, project, environment, status, before, cursor, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := []model.Operation{}
	for rows.Next() {
		o, err := scanOperation(rows)
		if err != nil {
			return nil, "", err
		}
		items = append(items, *o)
	}
	if len(items) > limit {
		return items[:limit], items[limit-1].ID, rows.Err()
	}
	return items, "", rows.Err()
}

func validateSpec(ctx context.Context, tx pgx.Tx, c Command, req model.CreateEnvironmentRequest) (model.EnvironmentSpec, error) {
	spec, err := resolveTemplate(ctx, tx, c.Tenant, c.Project, req, c.Action == "UPDATE_ENVIRONMENT" || c.Action == "PORTS_ENVIRONMENT")
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return spec, fmt.Errorf("%w: template not found", ErrInvalid)
		}
		if errors.Is(err, ErrInvalid) {
			return spec, err
		}
	}
	return spec, err
}

func (db *DB) enqueue(ctx context.Context, tx pgx.Tx, c Command) (Accepted, error) {
	var a Accepted
	var e *EnvironmentRecord
	var err error
	action := strings.TrimSuffix(c.Action, "_ENVIRONMENT")
	if action == "CREATE" && c.RetryID == "" && !c.commerceReplay {
		if c.Order != nil {
			if err := resolveOrder(ctx, tx, &c); err != nil {
				return a, err
			}
		}
		if c.Create.Lifecycle.TTLSeconds == 0 {
			if err := tx.QueryRow(ctx, `SELECT default_ttl_seconds FROM projects WHERE tenant_id=$1 AND id=$2`, c.Tenant, c.Project).Scan(&c.Create.Lifecycle.TTLSeconds); err != nil {
				return a, err
			}
		}
		spec, err := validateSpec(ctx, tx, c, c.Create)
		if err != nil {
			return a, err
		}
		e = &EnvironmentRecord{Environment: model.Environment{ID: identity.New("env"), TenantID: c.Tenant, ProjectID: c.Project, Revision: 1, Spec: spec, Name: spec.Name}}
		if err := insertEnvironment(ctx, tx, e, c.Actor); err != nil {
			return a, err
		}
		if c.Order != nil {
			if err := attachOrder(ctx, tx, e, c); err != nil {
				return a, err
			}
		}
	} else {
		e, err = scanEnvironmentRow(tx.QueryRow(ctx, environmentSelect+` WHERE e.tenant_id=$1 AND e.project_id=$2 AND e.id=$3 FOR UPDATE OF e`,
			c.Tenant, c.Project, c.EnvironmentID))
		if err != nil {
			return a, err
		}
		var busy bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tool_jobs WHERE environment_id=$1 AND status='RUNNING' AND deadline>now())`, e.ID).Scan(&busy); err != nil {
			return a, err
		}
		if busy {
			return a, ErrConflict
		}
		var locked bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM environment_copies WHERE source_id=$1 AND migrate AND finished_at IS NULL)
			OR ($2 AND EXISTS(SELECT 1 FROM environment_copies WHERE target_id=$1))`, e.ID, c.RetryID != "" && action == "CREATE").Scan(&locked); err != nil {
			return a, err
		}
		if locked {
			return a, ErrConflict
		}
		if err := authorizeCommerce(ctx, tx, e, c); err != nil {
			return a, err
		}
		if c.RetryID != "" {
			if e.Status.Phase != model.PhaseFailed {
				return a, ErrConflict
			}
			err = tx.QueryRow(ctx, `SELECT COALESCE(grace_seconds,0) FROM operations
				WHERE id=$1 AND environment_id=$2 AND target_revision=$3 AND status='FAILED' AND error_retryable
				AND id=(SELECT id FROM operations WHERE environment_id=$2 ORDER BY created_at DESC,id DESC LIMIT 1)`,
				c.RetryID, e.ID, e.Revision).Scan(&c.Grace)
			if errors.Is(err, pgx.ErrNoRows) {
				return a, ErrConflict
			}
			if err != nil {
				return a, err
			}
			a.RetriedOperationID = c.RetryID
			a.ResourceID = e.ID
		}
		if action != "DELETE" && (e.Status.DesiredState == model.DesiredDeleted || (action != "STOP" && !e.Status.ExpiresAt.After(time.Now()))) {
			return a, ErrConflict
		}
	}
	if (action == "PORTS" || action == "REINSTALL") && c.RetryID == "" && !c.commerceReplay {
		if c.ETag != fmt.Sprintf(`"revision-%d"`, e.Revision) {
			return a, ErrVersion
		}
		if e.Status.Phase != model.PhaseRunning && e.Status.Phase != model.PhaseStopped {
			return a, ErrConflict
		}
		if action == "PORTS" {
			if c.Ports == nil {
				return a, ErrInvalid
			}
			e.Spec.Ports = c.Ports
			e.Spec.PortCount = 0
			resolved, err := validateSpec(ctx, tx, c, e.Spec.CreateEnvironmentRequest)
			if err != nil {
				return a, err
			}
			e.Spec.Ports = resolved.Ports
			if err := reservePorts(ctx, tx, e); err != nil {
				return a, err
			}
		}
		// A rebuild creates a new immutable revision, but never resets a paid expiry.
		e.Revision++
		if err := insertSpec(ctx, tx, e, c.Actor); err != nil {
			return a, err
		}
		if _, err := tx.Exec(ctx, `UPDATE environments SET revision=$2 WHERE id=$1`, e.ID, e.Revision); err != nil {
			return a, err
		}
	}
	// Apply the deployment policy to the resolved template, including retries.
	if !c.AllowPublicPorts && (action == "CREATE" || action == "START" || action == "RESTART" || action == "PORTS" || action == "REINSTALL") {
		for _, port := range e.Spec.Ports {
			if port.Exposure == "PUBLIC" {
				return a, ErrForbidden
			}
		}
	}
	phase, desired := e.Status.Phase, e.Status.DesiredState
	switch action {
	case "CREATE":
		if c.commerceReplay {
			// The previous lease already activated the reservation on this node.
			if e.OrderID == "" || e.Status.NodeID == "" || e.Status.ObservedRevision != 0 || phase != model.PhaseStopped {
				return a, ErrConflict
			}
		} else {
			if e.Status.NodeID != "" {
				return a, ErrConflict
			}
			if err := db.assign(ctx, tx, e, c.AgentID, c.OfflineAfter, c.Copy != nil && c.Copy.BackupID != ""); err != nil {
				return a, err
			}
		}
		phase, desired = model.PhasePending, model.DesiredRunning
		a.ResolvedTemplateVersion = e.Spec.TemplateVersion
	case "REINSTALL", "PORTS":
		phase = model.PhaseUpdating
	case "UPDATE":
		if c.RetryID == "" && !c.commerceResize {
			if c.ETag != fmt.Sprintf(`"revision-%d"`, e.Revision) {
				return a, ErrVersion
			}
			if phase != model.PhaseRunning && phase != model.PhaseStopped {
				return a, ErrConflict
			}
			patch := model.UpdateEnvironmentRequest{Resources: &e.Spec.Resources, Lifecycle: &e.Spec.Lifecycle}
			oldDisk := e.Spec.Resources.Limits.EphemeralDiskGiB
			dec := json.NewDecoder(bytes.NewReader(c.Patch))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&patch); err != nil || patch.Resources == nil || patch.Lifecycle == nil {
				return a, ErrInvalid
			}
			if oldDisk != patch.Resources.Limits.EphemeralDiskGiB {
				return a, ErrCapability
			}
			if err := e.Spec.Validate(); err != nil {
				return a, fmt.Errorf("%w: %s", ErrInvalid, err)
			}
			if e.CreatedAt.Add(time.Duration(patch.Lifecycle.TTLSeconds) * time.Second).Before(time.Now()) {
				return a, ErrConflict
			}
			if _, err := validateSpec(ctx, tx, c, e.Spec.CreateEnvironmentRequest); err != nil {
				return a, err
			}
			if err := resize(ctx, tx, e, false); err != nil {
				return a, err
			}
			if err := updateSpec(ctx, tx, e, c.Actor); err != nil {
				return a, err
			}
		}
		phase = model.PhaseUpdating
	case "STOP", "START", "RESTART":
		expected := model.PhaseRunning
		if action == "START" {
			expected = model.PhaseStopped
		}
		reconcileStop := action == "STOP" && (c.commerceStop || c.fleetStop && phase == model.PhaseStopped)
		if c.RetryID == "" && phase != expected && !reconcileStop {
			return a, ErrConflict
		}
		if action == "STOP" {
			phase, desired = model.PhaseStopping, model.DesiredStopped
		} else {
			phase, desired = model.PhaseProvisioning, model.DesiredRunning
		}
	case "DELETE":
		if err := finishCopy(ctx, tx, e.ID, false); err != nil {
			return a, err
		}
		if phase == model.PhaseDeleted || phase == model.PhaseDeleting || phase == model.PhaseExpiring {
			err := tx.QueryRow(ctx, `SELECT id,status,created_at FROM operations WHERE environment_id=$1 AND operation_type='DELETE_ENVIRONMENT'
				ORDER BY created_at DESC LIMIT 1`, e.ID).Scan(&a.OperationID, &a.Status, &a.CreatedAt)
			a.EnvironmentID, a.Phase = e.ID, phase
			return a, err
		}
		if _, err := tx.Exec(ctx, `UPDATE operations SET status='CANCELED',finished_at=clock_timestamp()
			WHERE environment_id=$1 AND status IN ('RUNNING','QUEUED')`, e.ID); err != nil {
			return a, err
		}
		phase, desired = model.PhaseDeleting, model.DesiredDeleted
		if c.Actor == "ttl-controller" {
			phase = model.PhaseExpiring
		}
	default:
		return a, ErrInvalid
	}
	a.EnvironmentID, a.OperationID, a.Status, a.Phase = e.ID, identity.New("op"), model.OperationQueued, phase
	err = tx.QueryRow(ctx, `INSERT INTO operations (id,tenant_id,project_id,environment_id,retried_operation_id,
		operation_type,target_revision,request_id,grace_seconds) VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,$7,$8,NULLIF($9,0))
		RETURNING created_at`, a.OperationID, e.TenantID, e.ProjectID, e.ID, c.RetryID, c.Action, e.Revision, c.RequestID, c.Grace).Scan(&a.CreatedAt)
	if err != nil {
		return a, err
	}
	e.Status.DesiredState = desired
	if action == "DELETE" && e.Status.NodeID == "" {
		if err := db.finish(ctx, tx, e, a.OperationID, action, model.TaskResult{Success: true, Phase: model.PhaseDeleted}); err != nil {
			return a, err
		}
		a.Status, a.Phase = model.OperationSucceeded, model.PhaseDeleted
	} else if err := db.transition(ctx, tx, e, a.OperationID, phase, "", ""); err != nil {
		return a, err
	}
	err = db.CreateAuditLog(ctx, tx, &AuditLogEntry{TenantID: e.TenantID, ProjectID: e.ProjectID, ActorType: "client", ActorID: c.Actor,
		Action: c.Action, ResourceType: "environment", ResourceID: e.ID, RequestID: c.RequestID, SourceIP: c.SourceIP})
	return a, err
}

func (db *DB) transition(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, opID, phase, reason, message string) error {
	var version int64
	err := tx.QueryRow(ctx, `UPDATE environments SET phase=$2,desired_state=$3,node_id=NULLIF($4,''),
		status_reason=NULLIF($5,''),status_message=NULLIF($6,''),resource_version=resource_version+1
		WHERE id=$1 RETURNING resource_version`, e.ID, phase, e.Status.DesiredState, e.Status.NodeID, reason, message).Scan(&version)
	if err != nil {
		return err
	}
	id := identity.New("evt")
	kind := "environment.status.changed"
	if err := db.CreateEnvironmentEvent(ctx, tx, id, e.TenantID, e.ProjectID, e.ID, opID, kind, version, e.Status.Phase, phase, reason); err != nil {
		return err
	}
	if e.Spec.Callback != nil {
		payload, err := json.Marshal(map[string]any{"eventId": id, "eventType": kind, "schemaVersion": "1.0", "resourceRevision": version,
			"occurredAt": time.Now().UTC(), "projectId": e.ProjectID, "data": map[string]any{"environmentId": e.ID, "operationId": opID,
				"previousPhase": e.Status.Phase, "currentPhase": phase}})
		if err != nil {
			return err
		}
		return db.CreateOutboxEvent(ctx, tx, id, e.TenantID, e.ProjectID, "environment", e.ID, kind, version, payload)
	}
	return nil
}
