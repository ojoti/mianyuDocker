package api

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/release"
	"github.com/ojoti/mianyuDocker/internal/store"
)

var updateSnapshot = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[a-f0-9]{8}$`)

func (s *Server) mountUpdates(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/admin/updates", s.updates)
	m.HandleFunc("POST /api/v1/admin/updates", s.updates)
}

func (s *Server) updates(w http.ResponseWriter, r *http.Request) {
	c, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	if c.Subject != "console:admin" || c.TenantID != s.cfg.APITenantID || c.ProjectID != s.cfg.APIProjectID {
		s.failure(w, r, store.ErrForbidden)
		return
	}
	ctx := r.Context()
	if r.Method == "GET" {
		var info struct {
			release.Info
			Enabled    bool   `json:"enabled"`
			Status     string `json:"status"`
			Rollback   string `json:"rollback"`
			CheckError bool   `json:"checkError,omitempty"`
		}
		info.Current = release.Current
		err := s.store.Pool.QueryRow(ctx, `SELECT COALESCE(heartbeat > now()-interval '30 seconds',false),status,snapshot
			FROM platform_update WHERE singleton`).Scan(&info.Enabled, &info.Status, &info.Rollback)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		if r.URL.Query().Get("check") == "true" {
			info.Info, err = release.Check(ctx)
			info.CheckError = err != nil
		}
		sendJSON(w, 200, info)
		return
	}
	var input struct {
		Action   string `json:"action"`
		Version  string `json:"version"`
		Snapshot string `json:"snapshot"`
		Confirm  bool   `json:"confirm"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if readJSON(w, r, &input) != nil {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	var target string
	switch {
	case input.Action == "upgrade" && input.Version != "" && input.Snapshot == "":
		info, err := release.Check(ctx)
		if err != nil {
			writeError(w, r, 503, CodeRuntimeUnavailable, "cannot verify stable release", true)
			return
		}
		if !info.Available || input.Version != info.Latest {
			s.failure(w, r, store.ErrConflict)
			return
		}
		target = info.Latest
	case input.Action == "rollback" && input.Confirm && input.Version == "" && updateSnapshot.MatchString(input.Snapshot):
		target = input.Snapshot
	default:
		s.failure(w, r, store.ErrInvalid)
		return
	}
	tx, err := s.store.BeginTx(ctx)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE platform_update SET action=$1,target=$2,status='QUEUED',requested_at=now(),request_id=$3
		WHERE singleton AND heartbeat > now()-interval '30 seconds' AND status NOT IN ('RUNNING','QUEUED')
		AND ($1='upgrade' OR snapshot=$2)`, input.Action, target, identity.New("update"))
	if err == nil && tag.RowsAffected() != 1 {
		err = store.ErrConflict
	}
	if err == nil {
		err = s.store.CreateAuditLog(ctx, tx, &store.AuditLogEntry{TenantID: c.TenantID, ProjectID: c.ProjectID,
			ActorType: "admin", ActorID: c.Subject, Action: "SYSTEM_" + strings.ToUpper(input.Action),
			ResourceType: "platform", ResourceID: target, RequestID: requestIDFromContext(ctx), SourceIP: remoteIP(r)})
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 202, map[string]string{"status": "QUEUED"})
}
