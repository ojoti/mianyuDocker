package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/model"
)

type CopyInput struct {
	Name       string `json:"name"`
	NodeID     string `json:"nodeId,omitempty"`
	BackupID   string `json:"backupId,omitempty"`
	Migrate    bool   `json:"migrate,omitempty"`
	TTLSeconds int64  `json:"ttlSeconds,omitempty"`
}

func prepareCopy(ctx context.Context, tx pgx.Tx, c *Command) error {
	src, err := scanEnvironmentRow(tx.QueryRow(ctx, environmentSelect+`
		WHERE e.tenant_id=$1 AND e.project_id=$2 AND e.id=$3 FOR UPDATE OF e`, c.Tenant, c.Project, c.EnvironmentID))
	if err != nil {
		return err
	}
	if c.ETag != fmt.Sprintf(`"revision-%d"`, src.Revision) {
		return ErrVersion
	}
	q := c.Copy
	if src.OrderID != "" || src.Status.ObservedRevision != src.Revision || (src.Status.Phase != "RUNNING" && src.Status.Phase != "STOPPED" && !(src.Status.Phase == "DELETED" && q.BackupID != "" && !q.Migrate)) {
		return ErrConflict
	}
	if q.Migrate && (src.Status.Phase != "STOPPED" || src.Status.DesiredState != "STOPPED" || q.NodeID == "" || q.NodeID == src.Status.NodeID || q.TTLSeconds != 0 || (src.Spec.VolumePath != "" && q.BackupID == "")) {
		return ErrConflict
	}
	var locked bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM environment_copies WHERE source_id=$1 AND migrate AND finished_at IS NULL)
		OR ($2 AND EXISTS(SELECT 1 FROM tool_jobs WHERE environment_id=$1 AND finished_at IS NULL AND deadline>now()))`,
		src.ID, q.Migrate).Scan(&locked); err != nil {
		return err
	}
	if locked {
		return ErrConflict
	}
	if q.BackupID != "" {
		var node, path string
		var remote, cold, busy bool
		err = tx.QueryRow(ctx, `SELECT b.node_id,b.volume_path,b.remote,EXISTS(SELECT 1 FROM current_cold_backups WHERE id=b.id),
			EXISTS(SELECT 1 FROM tool_jobs j WHERE j.archive_id=b.id AND j.finished_at IS NULL)
			FROM tool_backups b
			WHERE b.tenant_id=$1 AND b.project_id=$2 AND b.environment_id=$3 AND b.id=$4 FOR UPDATE OF b`,
			c.Tenant, c.Project, src.ID, q.BackupID).Scan(&node, &path, &remote, &cold, &busy)
		if err != nil {
			return err
		}
		if busy || path == "" || path != src.Spec.VolumePath || q.Migrate && (!cold || !remote) {
			return ErrConflict
		}
		if !remote {
			if q.NodeID != "" && node != q.NodeID {
				return ErrConflict
			}
			q.NodeID = node
		}
	}
	req := src.Spec.CreateEnvironmentRequest
	req.Name, req.NodeID, req.Region = q.Name, q.NodeID, ""
	req.ClientReferenceID, req.Callback = "", nil
	if q.TTLSeconds != 0 {
		req.Lifecycle.TTLSeconds = q.TTLSeconds
	}
	if q.Migrate {
		remaining := int64(time.Until(*src.Status.ExpiresAt).Seconds())
		if remaining < 600 {
			return ErrConflict
		}
		req.Lifecycle.TTLSeconds = remaining
	}
	c.Create = req
	return nil
}

func recordCopy(ctx context.Context, tx pgx.Tx, c Command, target string) error {
	_, err := tx.Exec(ctx, `INSERT INTO environment_copies(target_id,source_id,backup_id,migrate) VALUES($1,$2,NULLIF($3,''),$4)`,
		target, c.EnvironmentID, c.Copy.BackupID, c.Copy.Migrate)
	return err
}

func attachRestore(ctx context.Context, tx pgx.Tx, t *model.AgentTask) error {
	q := model.ToolRequest{Kind: "RESTORE", NodeID: t.NodeID, EnvironmentID: t.EnvironmentID}
	err := tx.QueryRow(ctx, `SELECT c.source_id,c.backup_id,COALESCE(b.digest,''),COALESCE(b.remote,false) FROM environment_copies c
		JOIN environments e ON e.id=c.target_id
		LEFT JOIN tool_backups b ON b.id=c.backup_id AND b.environment_id=c.source_id AND b.tenant_id=e.tenant_id
			AND b.project_id=e.project_id AND (b.remote OR b.node_id=e.node_id) AND b.volume_path=$2
			AND (NOT c.migrate OR (b.remote AND EXISTS(SELECT 1 FROM current_cold_backups WHERE id=b.id)))
		WHERE c.target_id=$1 AND c.backup_id IS NOT NULL AND c.finished_at IS NULL`,
		t.EnvironmentID, t.Spec.VolumePath).Scan(&q.SourceEnvironmentID, &q.BackupID, &q.Digest, &q.Remote)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if q.Digest == "" || q.Validate() != nil {
		return ErrConflict
	}
	t.InitialRestore = &q
	return nil
}

func finishCopy(ctx context.Context, tx pgx.Tx, target string, success bool) error {
	var source, backup string
	var migrate bool
	err := tx.QueryRow(ctx, `UPDATE environment_copies SET finished_at=clock_timestamp(),succeeded=$2
		WHERE target_id=$1 AND finished_at IS NULL RETURNING source_id,COALESCE(backup_id,''),migrate`, target, success).Scan(&source, &backup, &migrate)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil || !success {
		return err
	}
	if backup != "" {
		if _, err = tx.Exec(ctx, `UPDATE tool_backups SET restored_at=now() WHERE id=$1 AND environment_id=$2`, backup, source); err != nil {
			return err
		}
	}
	if migrate {
		_, err = tx.Exec(ctx, `UPDATE ingress_routes SET environment_id=$1 WHERE environment_id=$2`, target, source)
	}
	return err
}
