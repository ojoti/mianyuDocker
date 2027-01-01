package api

import (
	"net/http"
	"strconv"

	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

func (s *Server) mountFleet(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/admin/nodes", func(w http.ResponseWriter, r *http.Request) {
		c, ok := requireAdmin(w, r)
		if !ok {
			return
		}
		nodes, err := s.store.FleetNodes(r.Context(), s.cfg.AgentID, s.cfg.NodeOfflineAfter)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		alerts, err := s.store.FleetAlerts(r.Context(), c.TenantID, c.ProjectID, s.cfg.AgentID)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		sendJSON(w, 200, map[string]any{"items": nodes, "alerts": alerts})
	})
	for pattern, action := range map[string]string{
		"POST /api/v1/admin/nodes":                "NODE_ENROLL",
		"PUT /api/v1/admin/nodes/{node}":          "NODE_UPDATE",
		"POST /api/v1/admin/nodes/{node}/rotate":  "NODE_ROTATE",
		"POST /api/v1/admin/nodes/{node}/disable": "NODE_DISABLE",
	} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			c, ok := requireAdmin(w, r)
			if !ok {
				return
			}
			var p store.FleetPolicy
			if action == "NODE_UPDATE" || action == "NODE_ENROLL" {
				if readJSON(w, r, &p) != nil {
					s.failure(w, r, store.ErrInvalid)
					return
				}
			}
			if id := r.PathValue("node"); id != "" {
				if p.ID != "" && id != p.ID {
					s.failure(w, r, store.ErrInvalid)
					return
				}
				p.ID = id
			}
			token, err := s.store.ChangeFleet(r.Context(), s.cfg.AgentID, p, store.AuditLogEntry{
				TenantID: c.TenantID, ProjectID: c.ProjectID, ActorType: "admin", ActorID: c.Subject,
				Action: action, RequestID: requestIDFromContext(r.Context()), SourceIP: remoteIP(r),
			})
			if err != nil {
				s.failure(w, r, err)
				return
			}
			if token == "" {
				w.WriteHeader(204)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			sendJSON(w, 200, map[string]string{"id": p.ID, "token": token})
		})
	}
	mux.HandleFunc("GET /api/v1/environments/{environmentId}/metrics", func(w http.ResponseWriter, r *http.Request) {
		e := s.environment(w, r, "environment:read")
		if e == nil {
			return
		}
		limit := 120
		if r.URL.Query().Has("limit") {
			n, err := strconv.Atoi(r.URL.Query().Get("limit"))
			if err != nil || n < 1 || n > 5760 {
				s.failure(w, r, store.ErrInvalid)
				return
			}
			limit = n
		}
		result, err := s.store.FleetMetrics(r.Context(), e.ID, limit)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		sendJSON(w, 200, result)
	})
}
