package api

import (
	"bytes"
	"image/png"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/store"
)

func (s *Server) mountWorkspace(m *http.ServeMux) {
	for _, name := range []string{"backups", "backup-jobs", "deliveries", "copies", "routes"} {
		m.HandleFunc("GET /api/v1/admin/"+name, s.workspaceList(name))
	}
	m.HandleFunc("GET /api/v1/admin/brand", s.brand)
	m.HandleFunc("PUT /api/v1/admin/brand", s.brand)
	m.HandleFunc("POST /api/v1/admin/deliveries/{id}/replay", s.replay)
	m.HandleFunc("POST /api/v1/admin/routes", s.editRoute)
	m.HandleFunc("DELETE /api/v1/admin/routes/{host}", s.editRoute)
}

func (s *Server) workspaceList(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := requireAdmin(w, r)
		if !ok {
			return
		}
		offset := 0
		filter := strings.TrimSpace(r.URL.Query().Get("q"))
		var err error
		if v := r.URL.Query().Get("offset"); v != "" {
			offset, err = strconv.Atoi(v)
		}
		if err != nil || offset < 0 || offset > 10000000 || len(filter) > 128 {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		var sql string
		switch name {
		case "backup-jobs":
			sql = `SELECT json_build_object('id',j.id,'kind',j.kind,'name',e.name,'backupId',j.archive_id,
			'status',CASE WHEN j.finished_at IS NULL AND j.deadline<=now() THEN 'FAILED' ELSE j.status END,
			'error',CASE WHEN j.finished_at IS NULL AND j.deadline<=now() THEN 'TOOL_TIMEOUT' ELSE j.error_code END,
			'createdAt',j.created_at,'finishedAt',j.finished_at,'actor',j.actor)
			FROM tool_jobs j JOIN environments e ON e.id=j.environment_id
			WHERE j.tenant_id=$1 AND j.project_id=$2 AND j.kind IN ('BACKUP','RESTORE','VERIFY_BACKUP','DROP_BACKUP')
			AND j.created_at>now()-interval '24 hours'
			AND ($3='' OR position(lower($3) in lower(concat_ws(' ',e.name,e.id,j.id,j.archive_id)))>0)
			ORDER BY j.created_at DESC,j.id DESC`
		case "backups":
			sql = `SELECT json_build_object('id',b.id,'name',e.name,'environmentId',e.id,'nodeId',b.node_id,'remote',b.remote,'size',b.size_bytes,
			'volumePath',b.volume_path,'digest',b.digest,'createdAt',b.created_at,'cold',b.cold,'restoredAt',b.restored_at,
			'verifiedAt',b.verified_at,'scheduled',b.scheduled,'phase',e.phase)
			FROM tool_backups b JOIN environments e ON e.id=b.environment_id
			WHERE b.tenant_id=$1 AND b.project_id=$2 AND ($3='' OR position(lower($3) in lower(concat_ws(' ',e.name,e.id,b.id,b.node_id)))>0)
			ORDER BY b.created_at DESC,b.id DESC`
		case "deliveries":
			sql = `SELECT json_build_object('id',o.id,'environmentId',o.aggregate_id,'type',o.event_type,'status',o.status,'attempts',o.delivery_attempts,
			'createdAt',o.created_at,'availableAt',o.available_at,'publishedAt',o.published_at,'error',o.last_error)
			FROM outbox_events o WHERE o.tenant_id=$1 AND o.project_id=$2 AND
			($3='' OR position(lower($3) in lower(concat_ws(' ',o.id,o.aggregate_id,o.status)))>0)
			ORDER BY o.created_at DESC,o.id DESC`
		case "routes":
			sql = `SELECT json_build_object('hostname',d.hostname,'name',e.name,'environmentId',e.id,'port',d.port_name,'phase',e.phase,'createdAt',d.created_at)
			FROM ingress_routes d JOIN environments e ON e.id=d.environment_id
			WHERE d.tenant_id=$1 AND d.project_id=$2 AND ($3='' OR position(lower($3) in lower(concat_ws(' ',d.hostname,e.name,e.id)))>0)
			ORDER BY d.created_at DESC,d.hostname`
		case "copies":
			sql = `SELECT json_build_object('source',e.name,'target',t.name,'targetId',t.id,'nodeId',t.node_id,'migrate',c.migrate,'backupId',c.backup_id,
			'status',CASE WHEN c.succeeded THEN 'SUCCEEDED' WHEN c.finished_at IS NULL THEN 'RUNNING' ELSE 'FAILED' END,'createdAt',c.created_at)
			FROM environment_copies c JOIN environments e ON e.id=c.source_id JOIN environments t ON t.id=c.target_id
			WHERE e.tenant_id=$1 AND e.project_id=$2 AND ($3='' OR position(lower($3) in lower(concat_ws(' ',e.name,e.id,t.name,t.id)))>0)
			ORDER BY c.created_at DESC,t.id`
		}
		rows, err := s.store.Pool.Query(r.Context(), sql+` LIMIT 21 OFFSET $4`, c.TenantID, c.ProjectID, filter, offset)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		items, err := pgx.CollectRows(rows, pgx.RowTo[map[string]any])
		if err != nil {
			s.failure(w, r, err)
			return
		}
		more := len(items) > 20
		if more {
			items = items[:20]
		}
		sendJSON(w, 200, map[string]any{"items": items, "more": more, "zone": s.ingress.zone})
	}
}

func (s *Server) replay(w http.ResponseWriter, r *http.Request) {
	c, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	if s.cfg.WebhookID == "" || c.ProjectID != s.cfg.APIProjectID || c.TenantID != s.cfg.APITenantID {
		s.failure(w, r, store.ErrCapability)
		return
	}
	var input struct {
		Attempts int `json:"attempts"`
	}
	if readJSON(w, r, &input) != nil || input.Attempts < 1 {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	id, ctx := r.PathValue("id"), r.Context()
	tx, err := s.store.BeginTx(ctx)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE outbox_events o SET status='PENDING',published_at=NULL,available_at=clock_timestamp(),
		replay_base=delivery_attempts,last_error=NULL,locked_by=NULL,lock_expires_at=NULL FROM environments e
		WHERE o.id=$1 AND o.tenant_id=$2 AND o.project_id=$3 AND o.aggregate_id=e.id AND e.webhook_id=$4
		AND o.status IN ('PUBLISHED','DEAD') AND o.delivery_attempts=$5`, id, c.TenantID, c.ProjectID, s.cfg.WebhookID, input.Attempts)
	if err == nil && tag.RowsAffected() != 1 {
		err = store.ErrConflict
	}
	if err == nil {
		err = s.toolAudit(ctx, tx, c, "WEBHOOK_REPLAY", id, remoteIP(r))
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 202, map[string]string{"eventId": id, "status": "PENDING"})
}

type branding struct {
	Accent string `json:"accent"`
	Logo   []byte `json:"logo,omitempty"`
}

func (s *Server) projectBrand(w http.ResponseWriter, r *http.Request, tenant, project string) {
	var b struct {
		branding
		Name string `json:"name"`
	}
	err := s.store.Pool.QueryRow(r.Context(), `SELECT COALESCE(b.accent,'blue'),b.logo,COALESCE(s.display_name,'mianyuDocker')
		FROM projects p LEFT JOIN project_brand b ON b.project_id=p.id LEFT JOIN platform_settings s ON s.project_id=p.id
		WHERE p.tenant_id=$1 AND p.id=$2`, tenant, project).Scan(&b.Accent, &b.Logo, &b.Name)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, b)
}

func (s *Server) brand(w http.ResponseWriter, r *http.Request) {
	c, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	b := branding{Accent: "blue"}
	if r.Method == "GET" {
		s.projectBrand(w, r, c.TenantID, c.ProjectID)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 200<<10)
	if readJSON(w, r, &b) != nil || len(b.Logo) > 128<<10 {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	switch b.Accent {
	case "blue", "teal", "rose", "violet":
	default:
		s.failure(w, r, store.ErrInvalid)
		return
	}
	if len(b.Logo) > 0 {
		cfg, err := png.DecodeConfig(bytes.NewReader(b.Logo))
		if err != nil || cfg.Width > 512 || cfg.Height > 512 {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		if _, err = png.Decode(bytes.NewReader(b.Logo)); err != nil {
			s.failure(w, r, store.ErrInvalid)
			return
		}
	} else {
		b.Logo = []byte{}
	}
	tx, err := s.store.BeginTx(ctx)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `INSERT INTO project_brand(project_id,accent,logo) VALUES($1,$2,$3)
		ON CONFLICT(project_id) DO UPDATE SET accent=excluded.accent,logo=excluded.logo`, c.ProjectID, b.Accent, b.Logo)
	if err == nil {
		err = s.toolAudit(ctx, tx, c, "BRAND_UPDATE", c.ProjectID, remoteIP(r))
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.failure(w, r, err)
		return
	}
	w.WriteHeader(204)
}
