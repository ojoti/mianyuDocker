package api

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/mianyu-cloud/mianyu-docker/internal/auth"
	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

// Non-idempotent commands are never re-leased after an unknown outcome.
func (s *Server) leaseTool(ctx context.Context, node string) (*model.AgentTask, error) {
	tx, err := s.store.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// Serialize pollers for one node without blocking other nodes or normal jobs.
	var locked bool
	err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1,2))`, node).Scan(&locked)
	if err != nil || !locked {
		return nil, err
	}
	_, err = tx.Exec(ctx, `WITH expired AS (
		UPDATE tool_jobs SET status='FAILED',finished_at=now(),error_code='TOOL_TIMEOUT',request_cipher=NULL
		WHERE deadline<=now() AND finished_at IS NULL
	), removed AS (
		DELETE FROM tool_jobs WHERE finished_at<=now()-interval '24 hours'
	)
	UPDATE tool_jobs SET result_cipher=NULL WHERE finished_at<=now()-interval '10 minutes'
		AND finished_at>now()-interval '24 hours' AND result_cipher IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	if err = s.scheduleBackup(ctx, tx, node); err != nil {
		return nil, err
	}
	task := model.AgentTask{Action: "TOOL", NodeID: node, LeaseToken: identity.New("lease")}
	var sealed []byte
	var kind string
	err = tx.QueryRow(ctx, `SELECT j.id,j.tenant_id,j.project_id,COALESCE(j.environment_id,''),j.revision,j.created_at,j.request_cipher,j.kind
		FROM tool_jobs j JOIN projects p ON p.id=j.project_id AND p.tenant_id=j.tenant_id
		JOIN tenants t ON t.id=p.tenant_id
		WHERE j.node_id=$1 AND j.status='QUEUED' AND j.deadline>now() AND t.status='ACTIVE' AND p.status='ACTIVE'
		AND NOT EXISTS(SELECT 1 FROM tool_jobs a WHERE a.node_id=$1 AND a.status='RUNNING')
		ORDER BY j.created_at LIMIT 1 FOR UPDATE OF j SKIP LOCKED`, node).
		Scan(&task.ID, &task.TenantID, &task.ProjectID, &task.EnvironmentID, &task.Revision, &task.CreatedAt, &sealed, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, tx.Commit(ctx)
	}
	if err != nil {
		return nil, err
	}
	fail := func() (*model.AgentTask, error) {
		_, err := tx.Exec(ctx, `UPDATE tool_jobs SET status='FAILED',error_code='TOOL_STALE',finished_at=now(),request_cipher=NULL WHERE id=$1`, task.ID)
		if err != nil {
			return nil, err
		}
		return nil, tx.Commit(ctx)
	}
	var q model.ToolRequest
	if err = s.openTool(task.ID, sealed, &q); err != nil || q.Validate() != nil || q.NodeID != node ||
		q.EnvironmentID != task.EnvironmentID || q.Kind != kind {
		return fail()
	}
	if task.EnvironmentID != "" {
		t, err := targetForTool(ctx, tx, task.TenantID, task.ProjectID, task.EnvironmentID)
		if err != nil {
			return nil, err
		}
		if !t.allows(kind) || (kind != "DROP_BACKUP" && (t.node != node || t.revision != task.Revision)) {
			return fail()
		}
		task.Spec.VolumePath = t.path
		task.Spec.RunAs = t.user
	}
	task.Tool = &q
	_, err = tx.Exec(ctx, `UPDATE tool_jobs SET status='RUNNING',lease_token=$2,deadline=now()+interval '9 minutes' WHERE id=$1`, task.ID, task.LeaseToken)
	if err != nil {
		return nil, err
	}
	return &task, tx.Commit(ctx)
}

func (s *Server) reportTool(ctx context.Context, node, id string, result model.TaskResult) error {
	if result.LeaseToken == "" {
		return store.ErrConflict
	}
	tx, err := s.store.BeginTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var tenant, project, actor, status, kind string
	var sealed []byte
	err = tx.QueryRow(ctx, `SELECT tenant_id,project_id,actor,status,kind,request_cipher FROM tool_jobs
		WHERE id=$1 AND node_id=$2 AND lease_token=$3 AND deadline>now() FOR UPDATE`,
		id, node, result.LeaseToken).Scan(&tenant, &project, &actor, &status, &kind, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrConflict
	}
	if err != nil {
		return err
	}
	if status == "SUCCEEDED" || status == "FAILED" {
		return nil
	}
	if status != "RUNNING" {
		return store.ErrConflict
	}
	var q model.ToolRequest
	if err = s.openTool(id, sealed, &q); err != nil {
		return err
	}
	if q.Kind != kind || q.NodeID != node {
		return store.ErrConflict
	}
	var data []byte
	status, code := "FAILED", "RUNTIME_ERROR"
	if result.Success {
		v := result.Tool
		if v == nil || len(v.Data) > model.ToolFileLimit || len(v.Output) > 256<<10 || len(v.Images) > 1000 || len(v.Files) > 1000 {
			return store.ErrInvalid
		}
		if kind == "BACKUP" || kind == "RESTORE" || kind == "DROP_BACKUP" {
			if v.BackupID != q.BackupID {
				return store.ErrInvalid
			}
			switch kind {
			case "BACKUP":
				digest, decodeErr := hex.DecodeString(v.Digest)
				if decodeErr != nil || len(digest) != 32 || strings.ToLower(v.Digest) != v.Digest || v.Size < 1024 || v.Size > 1<<30 {
					return store.ErrInvalid
				}
				_, err = tx.Exec(ctx, `INSERT INTO tool_backups(id,tenant_id,project_id,environment_id,node_id,digest,size_bytes,remote,scheduled,volume_path)
					SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,s.spec->>'volumePath' FROM environment_specs s JOIN tool_jobs j
					ON s.environment_id=j.environment_id AND s.revision=j.revision WHERE j.id=$10`,
					q.BackupID, tenant, project, q.EnvironmentID, node, v.Digest, v.Size, q.Remote, actor == "schedule", id)
			case "RESTORE":
				if v.Digest != q.Digest {
					return store.ErrInvalid
				}
				_, err = tx.Exec(ctx, `UPDATE tool_backups SET restored_at=now() WHERE id=$1 AND environment_id=$2 AND node_id=$3`, q.BackupID, q.EnvironmentID, node)
			case "DROP_BACKUP":
				_, err = tx.Exec(ctx, `DELETE FROM tool_backups WHERE id=$1 AND environment_id=$2 AND node_id=$3`, q.BackupID, q.EnvironmentID, node)
			}
			if err != nil {
				return err
			}
		}
		if data, err = s.sealTool("result:"+id, v); err != nil {
			return err
		}
		status, code = "SUCCEEDED", ""
	} else if result.Error != nil {
		switch result.Error.Code {
		case "TERMINAL_DISABLED", "IMAGE_PULL_FAILED", "CAPABILITY_UNSUPPORTED", "TOOL_TIMEOUT":
			code = result.Error.Code
		}
	}
	_, err = tx.Exec(ctx, `UPDATE tool_jobs SET status=$2,error_code=NULLIF($3,''),result_cipher=$4,
		request_cipher=NULL,finished_at=now() WHERE id=$1`, id, status, code, data)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Server) scheduleBackup(ctx context.Context, tx pgx.Tx, node string) error {
	var q model.ToolRequest
	var revision int64
	c := auth.Claims{Subject: "schedule"}
	err := tx.QueryRow(ctx, `SELECT b.tenant_id,b.project_id,e.id,e.revision,b.remote FROM tool_schedules b
		JOIN environments e ON e.id=b.environment_id JOIN projects p ON p.id=b.project_id JOIN tenants t ON t.id=b.tenant_id
		WHERE b.next_run<=now() AND e.node_id=$1 AND e.phase IN ('RUNNING','STOPPED') AND e.phase=e.desired_state
		AND e.observed_revision=e.revision AND e.expires_at>now() AND t.status='ACTIVE' AND p.status='ACTIVE'
		AND NOT EXISTS(SELECT 1 FROM tool_jobs j WHERE j.environment_id=e.id AND j.finished_at IS NULL)
		AND NOT EXISTS(SELECT 1 FROM operations o WHERE o.environment_id=e.id AND o.status IN ('QUEUED','RUNNING'))
		AND (SELECT count(*) FROM tool_backups a WHERE a.environment_id=e.id)<100
		ORDER BY b.next_run LIMIT 1 FOR UPDATE OF b,e SKIP LOCKED`, node).
		Scan(&c.TenantID, &c.ProjectID, &q.EnvironmentID, &revision, &q.Remote)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	q.NodeID, q.Kind, q.BackupID = node, "BACKUP", identity.New("bak")
	if _, err = s.insertTool(ctx, tx, c, q, revision, q.BackupID, []byte{}, ""); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE tool_schedules SET next_run=now()+make_interval(hours=>every_hours) WHERE environment_id=$1`, q.EnvironmentID)
	return err
}
