package api

import (
	"net"
	"net/http"
	"time"

	"github.com/ojoti/mianyuDocker/internal/store"
)

type backupSchedule struct {
	EveryHours int  `json:"everyHours"`
	Remote     bool `json:"remote"`
	KeepLast   int  `json:"keepLast"`
}

type backupEntry struct {
	Cold        bool       `json:"cold"`
	ID          string     `json:"id"`
	NodeID      string     `json:"nodeId"`
	Digest      string     `json:"digest"`
	Size        int64      `json:"size"`
	Remote      bool       `json:"remote"`
	Scheduled   bool       `json:"scheduled"`
	CreatedAt   time.Time  `json:"createdAt"`
	RestoredAt  *time.Time `json:"restoredAt,omitempty"`
	VerifiedAt  *time.Time `json:"verifiedAt,omitempty"`
	CurrentCold bool       `json:"currentCold"`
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
	err := s.store.Pool.QueryRow(ctx, `SELECT COALESCE(b.every_hours,0),COALESCE(b.remote,false),COALESCE(b.keep_last,0),b.next_run,
		COALESCE((SELECT j.status FROM tool_jobs j WHERE j.environment_id=e.id AND j.actor='schedule' ORDER BY created_at DESC LIMIT 1),'')
		FROM environments e LEFT JOIN tool_schedules b ON e.id=b.environment_id WHERE e.tenant_id=$1 AND e.project_id=$2 AND e.id=$3`,
		c.TenantID, c.ProjectID, id).Scan(&plan.EveryHours, &plan.Remote, &plan.KeepLast, &next, &lastStatus)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	rows, err := s.store.Pool.Query(ctx, `SELECT b.id,b.node_id,b.digest,b.size_bytes,b.remote,b.scheduled,b.created_at,b.restored_at,b.cold,b.verified_at,
		EXISTS(SELECT 1 FROM current_cold_backups WHERE id=b.id)
		FROM tool_backups b
		WHERE b.tenant_id=$1 AND b.project_id=$2 AND b.environment_id=$3 ORDER BY b.created_at DESC,b.id DESC`, c.TenantID, c.ProjectID, id)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	defer rows.Close()
	items := []backupEntry{}
	for rows.Next() {
		var item backupEntry
		if err = rows.Scan(&item.ID, &item.NodeID, &item.Digest, &item.Size, &item.Remote, &item.Scheduled, &item.CreatedAt, &item.RestoredAt, &item.Cold, &item.VerifiedAt, &item.CurrentCold); err != nil {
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
	if readJSON(w, r, &plan) != nil || plan == nil || plan.EveryHours < 0 || plan.EveryHours > 720 || plan.KeepLast < 0 || plan.KeepLast > 99 {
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
		_, err = tx.Exec(ctx, `INSERT INTO tool_schedules(tenant_id,project_id,environment_id,every_hours,remote,keep_last,next_run)
			VALUES($1,$2,$3,$4,$5,$6,now()+make_interval(hours=>$4))
			ON CONFLICT(environment_id) DO UPDATE SET every_hours=excluded.every_hours,remote=excluded.remote,keep_last=excluded.keep_last,
			next_run=CASE WHEN tool_schedules.every_hours<>excluded.every_hours OR tool_schedules.remote<>excluded.remote
				THEN excluded.next_run ELSE tool_schedules.next_run END`,
			c.TenantID, c.ProjectID, id, plan.EveryHours, plan.Remote, plan.KeepLast)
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
