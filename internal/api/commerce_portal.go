package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/auth"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

const portalCookie = "mianyu_portal"

func (s *Server) mountPortal(mux *http.ServeMux) {
	for file, mime := range map[string]string{"portal.html": "text/html; charset=utf-8", "portal.css": "text/css; charset=utf-8",
		"portal.js": "text/javascript; charset=utf-8", "mark.png": "image/png", "icons.svg": "image/svg+xml"} {
		path := file
		if path == "portal.html" {
			path = "{$}"
		}
		mux.HandleFunc("GET /portal/"+path, func(w http.ResponseWriter, r *http.Request) {
			data, err := consoleFiles.ReadFile("web/" + file)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Content-Type", mime)
			w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			_, _ = w.Write(data)
		})
	}
	for _, pattern := range []string{"POST /portal/login", "POST /portal/logout", "GET /portal/orders", "GET /portal/brand",
		"GET /portal/environments/{environmentId}/metrics", "GET /portal/environments/{environmentId}/backups",
		"GET /portal/environments/{environmentId}/jobs/{jobId}",
		"POST /portal/environments/{environmentId}/actions/{action}"} {
		mux.HandleFunc(pattern, s.portalRequest)
	}
}

func (s *Server) portalRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scheme := "http"
	if r.TLS != nil || strings.HasPrefix(s.cfg.PublicBaseURL, "https://") {
		scheme = "https"
	}
	origin, site := r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site")
	if r.Header.Get("X-Mianyu-Portal") != "1" || (origin != "" && !strings.EqualFold(origin, scheme+"://"+r.Host)) ||
		(site != "" && site != "same-origin") {
		s.failure(w, r, store.ErrForbidden)
		return
	}
	cookie := &http.Cookie{Name: portalCookie, Path: "/portal/", HttpOnly: true, Secure: scheme == "https", SameSite: http.SameSiteStrictMode, MaxAge: 3600}
	var session string
	if old, err := r.Cookie(portalCookie); err == nil {
		session = old.Value
	}
	c := s.commerceCommand(r, auth.Claims{})
	unauthorized := func() { writeError(w, r, 401, CodeUnauthorized, "invalid or expired portal session", false) }
	switch r.URL.Path {
	case "/portal/login":
		var body struct {
			Ticket string `json:"ticket"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		if readJSON(w, r, &body) != nil || body.Ticket == "" {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		value, err := s.store.ExchangeTicket(r.Context(), c, body.Ticket, session)
		if errors.Is(err, pgx.ErrNoRows) {
			unauthorized()
			return
		}
		if err != nil {
			s.failure(w, r, err)
			return
		}
		cookie.Value = value
		http.SetCookie(w, cookie)
		w.WriteHeader(204)
		return
	case "/portal/logout":
		if session != "" {
			if err := s.store.LogoutPortal(r.Context(), session); err != nil {
				s.failure(w, r, err)
				return
			}
		}
		cookie.MaxAge = -1
		http.SetCookie(w, cookie)
		w.WriteHeader(204)
		return
	}
	if session == "" {
		unauthorized()
		return
	}
	c.EnvironmentID = r.PathValue("environmentId")
	user, err := s.store.PortalSession(r.Context(), session, c.EnvironmentID)
	if errors.Is(err, pgx.ErrNoRows) {
		if c.EnvironmentID != "" {
			s.failure(w, r, store.ErrForbidden)
		} else {
			unauthorized()
		}
		return
	}
	if err != nil {
		s.failure(w, r, err)
		return
	}
	c.Tenant, c.Project, c.Actor = user.Tenant, user.Project, "portal:"+user.ID
	if r.Method == "GET" {
		if r.URL.Path == "/portal/brand" {
			s.projectBrand(w, r, c.Tenant, c.Project)
		} else if c.EnvironmentID == "" {
			s.sendOrders(w, r, c, user.ID, &user)
		} else {
			s.portalDetails(w, r, c)
		}
		return
	}
	if c.Key == "" || len(c.Key) > 128 {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	allowed, err := s.store.TakePortalMutation(r.Context(), user)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	if !allowed {
		throttled(w, r)
		return
	}
	switch r.PathValue("action") {
	case "start", "stop", "restart":
		c.Action = strings.ToUpper(r.PathValue("action")) + "_ENVIRONMENT"
	case "reinstall":
		c.Action, c.AllowWrite, c.ETag = "REINSTALL_ENVIRONMENT", true, r.Header.Get("If-Match")
		if c.ETag == "" {
			writeError(w, r, 428, CodeSpecVersionConflict, "If-Match required", false)
			return
		}
	case "backup", "restore":
		s.portalBackup(w, r, c)
		return
	default:
		s.failure(w, r, store.ErrForbidden)
		return
	}
	if r.ContentLength != 0 {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	c.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(c.Actor+":"+c.Action+":"+c.EnvironmentID+":"+c.ETag)))
	c.AllowOperate = true
	accepted, err := s.store.Submit(r.Context(), c)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 202, accepted)
}

func (s *Server) portalDetails(w http.ResponseWriter, r *http.Request, c store.Command) {
	ctx := r.Context()
	if id := r.PathValue("jobId"); id != "" {
		var status string
		err := s.store.Pool.QueryRow(ctx, `SELECT CASE WHEN finished_at IS NULL AND deadline<=now() THEN 'FAILED' ELSE status END
			FROM tool_jobs WHERE id=$1 AND tenant_id=$2 AND project_id=$3 AND actor=$4 AND environment_id=$5
			AND kind IN ('BACKUP','RESTORE')`, id, c.Tenant, c.Project, c.Actor, c.EnvironmentID).Scan(&status)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		sendJSON(w, 200, map[string]string{"status": status})
		return
	}
	if strings.HasSuffix(r.URL.Path, "/metrics") {
		metrics, err := s.store.FleetMetrics(ctx, c.EnvironmentID, 120)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		sendJSON(w, 200, metrics)
		return
	}
	rows, err := s.store.Pool.Query(ctx, `SELECT json_build_object('id',id,'size',size_bytes,'createdAt',created_at)
		FROM tool_backups WHERE tenant_id=$1 AND project_id=$2 AND environment_id=$3 ORDER BY created_at DESC`,
		c.Tenant, c.Project, c.EnvironmentID)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	items, err := pgx.CollectRows(rows, pgx.RowTo[map[string]any])
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) portalBackup(w http.ResponseWriter, r *http.Request, c store.Command) {
	q := model.ToolRequest{Kind: strings.ToUpper(r.PathValue("action")), EnvironmentID: c.EnvironmentID}
	if q.Kind == "RESTORE" {
		var body struct {
			BackupID string `json:"backupId"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		if readJSON(w, r, &body) != nil {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		q.BackupID = body.BackupID
	} else if r.ContentLength != 0 {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	hash := sha256.Sum256([]byte(q.Kind + ":" + c.EnvironmentID + ":" + q.BackupID))
	if q.Kind == "BACKUP" {
		q.BackupID = identity.New("bak")
	}
	if q.Validate() != nil {
		s.failure(w, r, store.ErrInvalid)
		return
	}
	claims := auth.Claims{TenantID: c.Tenant, ProjectID: c.Project, Subject: c.Actor}
	id, err := s.enqueueTool(r.Context(), claims, q, c.Key, hash[:], c.SourceIP)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 202, map[string]string{"id": id})
}

func toolActorType(actor string) string {
	if strings.HasPrefix(actor, "portal:") {
		return "customer"
	}
	return "admin"
}

func checkPortalTool(ctx context.Context, tx pgx.Tx, actor, tenant, project string, q model.ToolRequest) error {
	customer, ok := strings.CutPrefix(actor, "portal:")
	if !ok {
		return nil
	}
	if (q.Kind != "BACKUP" && q.Kind != "RESTORE") || q.ArchiveEnvironment() != q.EnvironmentID {
		return store.ErrForbidden
	}
	var permitted bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM commerce_status WHERE
		tenant_id=$1 AND project_id=$2 AND customer_id=$3 AND environment_id=$4 AND suspension='')`,
		tenant, project, customer, q.EnvironmentID).Scan(&permitted); err != nil {
		return err
	}
	if !permitted {
		return store.ErrConflict
	}
	return nil
}
