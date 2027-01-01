package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const environmentSelect = `
	SELECT e.id,e.tenant_id,e.project_id,COALESCE(e.client_reference_id,''),e.name,COALESCE(e.description,''),
	e.revision,e.resource_version,s.spec,e.desired_state,e.phase,e.observed_revision,COALESCE(e.node_id,''),
	COALESCE(e.status_reason,''),COALESCE(e.status_message,''),e.started_at,e.expires_at,e.endpoints,e.created_at,e.updated_at,
	COALESCE((SELECT co.id FROM commerce_orders co WHERE co.environment_id=e.id),'')
	FROM environments e JOIN environment_specs s ON s.environment_id=e.id AND s.revision=e.revision`

func scanEnvironmentRow(row scanner) (*EnvironmentRecord, error) {
	var e EnvironmentRecord
	s := &e.Status
	err := row.Scan(&e.ID, &e.TenantID, &e.ProjectID, &e.ClientReferenceID, &e.Name, &e.Description,
		&e.Revision, &e.ResourceVersion, &e.Spec, &s.DesiredState, &s.Phase, &s.ObservedRevision, &s.NodeID,
		&s.Reason, &s.Message, &s.StartedAt, &s.ExpiresAt, &s.Endpoints, &e.CreatedAt, &e.UpdatedAt, &e.OrderID)
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func (db *DB) GetEnvironment(ctx context.Context, tenantID, projectID, envID string) (*EnvironmentRecord, error) {
	rec, err := scanEnvironmentRow(db.Pool.QueryRow(ctx, environmentSelect+`
		WHERE e.tenant_id=$1 AND e.project_id=$2 AND e.id=$3`, tenantID, projectID, envID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

func (db *DB) ListEnvironments(ctx context.Context, tenantID, projectID, phase, clientRef string, limit int, cursor string) ([]EnvironmentRecord, string, error) {
	var before *time.Time
	if cursor != "" {
		t, err := time.Parse(time.RFC3339Nano, cursor)
		if err != nil {
			return nil, "", err
		}
		before = &t
	}
	rows, err := db.Pool.Query(ctx, environmentSelect+`
		WHERE e.tenant_id=$1 AND e.project_id=$2 AND e.deleted_at IS NULL
		AND ($3='' OR e.phase=$3) AND ($4='' OR e.client_reference_id=$4)
		AND ($5::timestamptz IS NULL OR e.created_at<$5)
		ORDER BY e.created_at DESC,e.id LIMIT $6`, tenantID, projectID, phase, clientRef, before, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := []EnvironmentRecord{}
	for rows.Next() {
		e, err := scanEnvironmentRow(rows)
		if err != nil {
			return nil, "", err
		}
		items = append(items, *e)
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		next = items[limit-1].CreatedAt.Format(time.RFC3339Nano)
	}
	return items, next, rows.Err()
}

func insertSpec(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, actor string) error {
	data, err := json.Marshal(e.Spec)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO environment_specs
		(environment_id,revision,tenant_id,project_id,spec,spec_sha256,created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, e.ID, e.Revision, e.TenantID, e.ProjectID, data, fmt.Sprintf("%x", sha256.Sum256(data)), actor)
	return err
}

func insertEnvironment(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, actor string) error {
	spec := e.Spec
	r := spec.Resources.Limits
	var webhookID *string
	if spec.Callback != nil {
		webhookID = &spec.Callback.WebhookID
	}
	err := tx.QueryRow(ctx, `INSERT INTO environments
		(id,tenant_id,project_id,client_reference_id,name,description,template_id,template_version,
		cpu_milli,memory_mib,ephemeral_disk_gib,pids_limit,stop_grace_period_seconds,expires_at,labels,webhook_id)
		VALUES ($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,$10,$11,$12,$13,
		clock_timestamp()+$14::bigint*interval '1 second',$15,$16)
		RETURNING created_at, expires_at`, e.ID, e.TenantID, e.ProjectID, spec.ClientReferenceID, spec.Name, spec.Description,
		spec.TemplateID, spec.TemplateVersion, r.CPUMilli, r.MemoryMiB, r.EphemeralDiskGiB, r.PIDs,
		spec.Lifecycle.StopGracePeriodSeconds, spec.Lifecycle.TTLSeconds, spec.Labels, webhookID).Scan(&e.CreatedAt, &e.Status.ExpiresAt)
	if err != nil {
		return err
	}
	return insertSpec(ctx, tx, e, actor)
}

func updateSpec(ctx context.Context, tx pgx.Tx, e *EnvironmentRecord, actor string) error {
	e.Revision++
	if err := insertSpec(ctx, tx, e, actor); err != nil {
		return err
	}
	r := e.Spec.Resources.Limits
	_, err := tx.Exec(ctx, `UPDATE environments SET revision=$2,cpu_milli=$3,memory_mib=$4,
		pids_limit=$5,stop_grace_period_seconds=$6,expires_at=created_at+$7::bigint*interval '1 second'
		WHERE id=$1`, e.ID, e.Revision, r.CPUMilli, r.MemoryMiB, r.PIDs, e.Spec.Lifecycle.StopGracePeriodSeconds, e.Spec.Lifecycle.TTLSeconds)
	return err
}
