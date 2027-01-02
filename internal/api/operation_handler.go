package api

import (
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/store"
)

func (s *Server) handleOperations(w http.ResponseWriter, r *http.Request) {
	c, ok := requireScope(w, r, "environment:read")
	if !ok {
		return
	}
	q := r.URL.Query()
	limit := 50
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > 200 {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		limit = n
	}
	switch q.Get("status") {
	case "", "QUEUED", "RUNNING", "SUCCEEDED", "FAILED", "CANCELED":
	default:
		s.failure(w, r, store.ErrInvalid)
		return
	}
	items, next, err := s.store.ListOperations(r.Context(), c.TenantID, c.ProjectID, q.Get("environmentId"), q.Get("status"), q.Get("cursor"), limit)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, map[string]any{"items": items, "nextCursor": next})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	c, ok := requireScope(w, r, "environment:read")
	if !ok {
		return
	}
	primary := c.ProjectID == s.cfg.APIProjectID && c.TenantID == s.cfg.APITenantID
	if !primary && r.Context().Value(ctxAdmin) != true {
		s.failure(w, r, store.ErrForbidden)
		return
	}
	ctx := r.Context()
	quota, err := s.store.GetQuota(ctx, c.TenantID, c.ProjectID)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	if quota == nil {
		s.failure(w, r, pgx.ErrNoRows)
		return
	}
	settings, err := s.settings(ctx, c)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	nodes, err := s.store.FleetNodes(ctx, s.cfg.AgentID, s.cfg.NodeOfflineAfter)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	node := store.FleetNode{FleetPolicy: store.FleetPolicy{ID: s.cfg.AgentID}, Status: "UNREGISTERED"}
	for _, n := range nodes {
		if n.Local || n.Status == "READY" {
			node = n
		}
		if n.Status == "READY" {
			break
		}
	}
	hook := ""
	if primary {
		hook = s.cfg.WebhookID
	}
	sendJSON(w, 200, map[string]any{"projectId": c.ProjectID, "primary": primary, "quota": quota.Quota, "reserved": quota.Reserved,
		"displayName": settings.Name, "defaultTTLSeconds": settings.TTL,
		"node": node, "nodes": nodes, "allowPublicPorts": s.cfg.AllowPublicPorts, "webhookId": hook})
}

func (s *Server) handleGetOperation(w http.ResponseWriter, r *http.Request) {
	c, ok := requireScope(w, r, "environment:read")
	if !ok {
		return
	}
	op, err := s.store.GetOperation(r.Context(), c.TenantID, c.ProjectID, r.PathValue("operationId"))
	if err == nil && op == nil {
		err = pgx.ErrNoRows
	}
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, op)
}
