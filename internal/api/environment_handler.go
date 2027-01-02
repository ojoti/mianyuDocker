package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

func (s *Server) failure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrInvalid):
		writeError(w, r, 400, CodeValidationError, err.Error(), false)
	case errors.Is(err, store.ErrForbidden):
		writeError(w, r, 403, CodeForbidden, "access denied", false)
	case errors.Is(err, pgx.ErrNoRows):
		code := CodeEnvironmentNotFound
		if r.PathValue("operationId") != "" {
			code = CodeOperationNotFound
		}
		writeError(w, r, 404, code, "resource not found", false)
	case errors.Is(err, store.ErrConflict):
		writeError(w, r, 409, CodeStateConflict, err.Error(), false)
	case errors.Is(err, store.ErrKey):
		writeError(w, r, 409, CodeIdempotencyKeyReused, err.Error(), false)
	case errors.Is(err, store.ErrQuota):
		writeError(w, r, 409, CodeQuotaExceeded, err.Error(), false)
	case errors.Is(err, store.ErrVersion):
		writeError(w, r, 412, CodeSpecVersionConflict, err.Error(), false)
	case errors.Is(err, store.ErrCapability):
		writeError(w, r, 422, CodeCapabilityUnsupported, err.Error(), false)
	case errors.Is(err, store.ErrCapacity):
		writeError(w, r, 503, CodeCapacityUnavailable, err.Error(), true)
	default:
		s.logger.Error("request failed", "requestId", requestIDFromContext(r.Context()), "error", err)
		writeError(w, r, 503, CodeRuntimeUnavailable, "service temporarily unavailable", true)
	}
}

func (s *Server) handleGetQuota(w http.ResponseWriter, r *http.Request) {
	c, ok := requireScope(w, r, "environment:read")
	if !ok {
		return
	}
	q, err := s.store.GetQuota(r.Context(), c.TenantID, c.ProjectID)
	if err == nil && q == nil {
		err = pgx.ErrNoRows
	}
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, q)
}

func (s *Server) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	c, ok := requireScope(w, r, "environment:read")
	if !ok {
		return
	}
	items, err := s.store.ListTemplates(r.Context(), c.TenantID, c.ProjectID)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) environment(w http.ResponseWriter, r *http.Request, scope string) *store.EnvironmentRecord {
	c, ok := requireScope(w, r, scope)
	if !ok {
		return nil
	}
	rec, err := s.store.GetEnvironment(r.Context(), c.TenantID, c.ProjectID, r.PathValue("environmentId"))
	if err == nil && rec == nil {
		err = pgx.ErrNoRows
	}
	if err != nil {
		s.failure(w, r, err)
		return nil
	}
	return rec
}

func (s *Server) handleGetEnvironment(w http.ResponseWriter, r *http.Request) {
	e := s.environment(w, r, "environment:read")
	if e == nil {
		return
	}
	w.Header().Set("ETag", fmt.Sprintf(`"revision-%d"`, e.Revision))
	sendJSON(w, 200, e)
}

func pagination(r *http.Request) (int, string, error) {
	q := r.URL.Query()
	limit := 50
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > 200 {
			return 0, "", store.ErrInvalid
		}
		limit = n
	}
	cursor := q.Get("cursor")
	if cursor != "" && !strings.HasSuffix(r.URL.Path, "/environments") {
		if _, err := time.Parse(time.RFC3339Nano, cursor); err != nil {
			return 0, "", store.ErrInvalid
		}
	}
	return limit, cursor, nil
}

func (s *Server) handleListEnvironments(w http.ResponseWriter, r *http.Request) {
	c, ok := requireScope(w, r, "environment:read")
	if !ok {
		return
	}
	limit, cursor, err := pagination(r)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	q := r.URL.Query()
	items, next, err := s.store.ListEnvironments(r.Context(), c.TenantID, c.ProjectID, q.Get("phase"), q.Get("clientReferenceId"), strings.TrimSpace(q.Get("q")), q.Get("sort"), limit, cursor)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, map[string]any{"items": items, "nextCursor": next})
}

func (s *Server) handleGetEvents(w http.ResponseWriter, r *http.Request) {
	e := s.environment(w, r, "environment:read")
	if e == nil {
		return
	}
	limit, cursor, err := pagination(r)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	items, next, err := s.store.ListEnvironmentEvents(r.Context(), e.TenantID, e.ID, limit, cursor)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	sendJSON(w, 200, map[string]any{"items": items, "nextCursor": next})
}

func (s *Server) write(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		claims, ok := claimsFromContext(r.Context())
		if !ok || r.PathValue("projectId") != "" && r.PathValue("projectId") != claims.ProjectID {
			s.failure(w, r, store.ErrForbidden)
			return
		}
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		cmd := store.Command{
			Tenant: claims.TenantID, Project: claims.ProjectID, Actor: claims.Subject, SourceIP: ip, RequestID: requestIDFromContext(r.Context()),
			Method: r.Method, Path: r.URL.Path, Key: strings.TrimSpace(r.Header.Get("Idempotency-Key")), Action: action,
			EnvironmentID: r.PathValue("environmentId"), RetryID: r.PathValue("operationId"), ETag: r.Header.Get("If-Match"),
			AgentID: s.cfg.AgentID, AllowPublicPorts: s.cfg.AllowPublicPorts,
			AllowWrite: claims.HasScope("environment:write"), AllowOperate: claims.HasScope("environment:operate"), OfflineAfter: s.cfg.NodeOfflineAfter,
		}
		if cmd.Key == "" || len(cmd.Key) > 128 {
			writeError(w, r, 400, CodeValidationError, "Idempotency-Key required (1-128 characters)", false)
			return
		}
		if (action == "UPDATE_ENVIRONMENT" || action == "PORTS_ENVIRONMENT" || action == "REINSTALL_ENVIRONMENT" || action == "CLONE_ENVIRONMENT") && cmd.ETag == "" {
			writeError(w, r, 428, CodeSpecVersionConflict, "If-Match required", false)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
		if err != nil {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		body = bytes.TrimSpace(body)
		if len(body) == 0 {
			body = []byte("{}")
		}
		if body[0] != '{' || !json.Valid(body) || bytes.Contains(body, []byte(`\u0000`)) {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		decoded := json.NewDecoder(bytes.NewReader(body))
		decoded.DisallowUnknownFields()
		switch action {
		case "CLONE_ENVIRONMENT":
			cmd.Copy = &store.CopyInput{}
			err = decoded.Decode(cmd.Copy)
			if !claims.HasScope("environment:read") || (cmd.Copy.BackupID != "" || cmd.Copy.Migrate) && r.Context().Value(ctxAdmin) != true {
				s.failure(w, r, store.ErrForbidden)
				return
			}
			cmd.Action = "CREATE_ENVIRONMENT"
		case "CREATE_ENVIRONMENT":
			err = decoded.Decode(&cmd.Create)
			if cmd.Create.Image != nil {
				s.failure(w, r, store.ErrForbidden)
				return
			}
			if cmd.Create.Callback != nil && (s.cfg.WebhookID == "" || cmd.Create.Callback.WebhookID != s.cfg.WebhookID || claims.TenantID != s.cfg.APITenantID || claims.ProjectID != s.cfg.APIProjectID) {
				s.failure(w, r, store.ErrCapability)
				return
			}
			for _, v := range cmd.Create.Env {
				if v.ValueFrom != nil {
					s.failure(w, r, store.ErrCapability)
					return
				}
			}
		case "UPDATE_ENVIRONMENT":
			var patch model.UpdateEnvironmentRequest
			err = decoded.Decode(&patch)
			if patch.Resources == nil && patch.Lifecycle == nil {
				err = store.ErrInvalid
			}
			cmd.Patch = body
		case "PORTS_ENVIRONMENT":
			var change struct {
				Ports []model.Port `json:"ports"`
			}
			err = decoded.Decode(&change)
			if change.Ports == nil {
				err = store.ErrInvalid
			}
			cmd.Ports = change.Ports
		case "STOP_ENVIRONMENT":
			var options struct {
				Grace *int `json:"gracePeriodSeconds"`
			}
			err = decoded.Decode(&options)
			if options.Grace != nil {
				cmd.Grace = *options.Grace
				if cmd.Grace < 1 || cmd.Grace > 300 {
					err = store.ErrInvalid
				}
			}
		default:
			err = decoded.Decode(&struct{}{})
		}
		if err != nil {
			writeError(w, r, 400, CodeValidationError, err.Error(), false)
			return
		}
		var obj map[string]any
		canonical := json.NewDecoder(bytes.NewReader(body))
		canonical.UseNumber()
		if err := canonical.Decode(&obj); err != nil {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		data, _ := json.Marshal([]any{cmd.ETag, obj})
		cmd.Hash = fmt.Sprintf("%x", sha256.Sum256(data))
		accepted, err := s.store.Submit(r.Context(), cmd)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		w.Header().Set("Location", "/api/v1/environments/"+accepted.EnvironmentID)
		w.Header().Set("Operation-Location", "/api/v1/operations/"+accepted.OperationID)
		sendJSON(w, 202, accepted)
	}
}
