package api

import (
	"net"
	"net/http"
	"time"

	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

type backupSchedule struct {
	EveryHours int  `json:"everyHours"`
	Remote     bool `json:"remote"`
}

type backupEntry struct {
	ID         string     `json:"id"`
	NodeID     string     `json:"nodeId"`
	Digest     string     `json:"digest"`
	Size       int64      `json:"size"`
	Remote     bool       `json:"remote"`
	Scheduled  bool       `json:"scheduled"`
	CreatedAt  time.Time  `json:"createdAt"`
	RestoredAt *time.Time `json:"restoredAt,omitempty"`
}

func (s *Server) getBackups(w http.ResponseWriter, r *http.Request) {
	c, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	ctx, id := r.Context(), r.PathValue("environmentId")
	var plan backupSchedule
	var next *time.Time
	var lastStatus string
	err := s.store.Pool.QueryRow(ctx, `SELECT COALESCE(b.every_hours,0),COALESCE(b.remote,false),b.next_run,
		COALESCE((SELECT j.status FROM tool_jobs j WHERE j.environment_id=e.id AND j.actor='schedule' ORDER BY created_at DESC LIMIT 1),'')
		FROM environments e LEFT JOIN tool_schedules b ON e.id=b.environment_id WHERE e.tenant_id=$1 AND e.project_id=$2 AND e.id=$3`,
		c.TenantID, c.ProjectID, id).Scan(&plan.EveryHours, &plan.Remote, &next, &lastStatus)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	rows, err := s.store.Pool.Query(ctx, `SELECT id,node_id,digest,size_bytes,remote,scheduled,created_at,restored_at FROM tool_backups
		WHERE tenant_id=$1 AND project_id=$2 AND environment_id=$3 ORDER BY created_at DESC`, c.TenantID, c.ProjectID, id)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	defer rows.Close()
	items := []backupEntry{}
	for rows.Next() {
		var item backupEntry
		if err = rows.Scan(&item.ID, &item.NodeID, &item.Digest, &item.Size, &item.Remote, &item.Scheduled, &item.CreatedAt, &item.RestoredAt); err != nil {
			s.failure(w, r, err)
			return
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, map[string]any{"items": items, "schedule": plan, "nextRun": next, "lastStatus": lastStatus})
}

func (s *Server) setBackupSchedule(w http.ResponseWriter, r *http.Request) {
	c, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	ctx, id := r.Context(), r.PathValue("environmentId")
	var plan *backupSchedule
	if readJSON(w, r, &plan) != nil || plan == nil || plan.EveryHours < 0 || plan.EveryHours > 720 {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	tx, err := s.store.BeginTx(ctx)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	t, err := targetForTool(ctx, tx, c.TenantID, c.ProjectID, id)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	if plan.EveryHours == 0 {
		_, err = tx.Exec(ctx, `DELETE FROM tool_schedules WHERE environment_id=$1`, id)
	} else {
		if !t.allows("BACKUP") {
			s.failure(w, r, store.ErrConflict)
			return
		}
		_, err = tx.Exec(ctx, `INSERT INTO tool_schedules(tenant_id,project_id,environment_id,every_hours,remote,next_run)
			VALUES($1,$2,$3,$4,$5,now()+make_interval(hours=>$4))
			ON CONFLICT(environment_id) DO UPDATE SET every_hours=excluded.every_hours,remote=excluded.remote,next_run=excluded.next_run
			WHERE tool_schedules.every_hours<>excluded.every_hours OR tool_schedules.remote<>excluded.remote`,
			c.TenantID, c.ProjectID, id, plan.EveryHours, plan.Remote)
	}
	if err == nil {
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		err = s.toolAudit(ctx, tx, c, "TOOL_SCHEDULE", id, ip)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
