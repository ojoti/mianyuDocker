package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/mianyu-cloud/mianyu-docker/internal/auth"
	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
)

// contextKey is an unexported type to avoid key collisions.
type contextKey string

const (
	ctxRequestID contextKey = "requestID"
	ctxClaims    contextKey = "claims"
	ctxAdmin     contextKey = "console-admin"
)

// requestIDFromContext extracts the request ID stored by requestIDMiddleware.
func requestIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(ctxRequestID).(string); ok {
		return v
	}
	return ""
}

func requireAdmin(w http.ResponseWriter, r *http.Request) (auth.Claims, bool) {
	c, ok := claimsFromContext(r.Context())
	if !ok || r.Context().Value(ctxAdmin) != true || c.Subject != "console:admin" {
		writeError(w, r, http.StatusForbidden, CodeForbidden, "administrator session required", false)
		return auth.Claims{}, false
	}
	return c, true
}

// claimsFromContext extracts the JWT claims stored by authMiddleware.
func claimsFromContext(ctx context.Context) (auth.Claims, bool) {
	v, ok := ctx.Value(ctxClaims).(auth.Claims)
	return v, ok
}

// requestIDMiddleware generates or propagates an X-Request-ID and stores it in
// the request context. The header is always set on the response.
func requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if id == "" || len(id) > 128 {
			id = identity.New("req")
		}
		w.Header().Set("X-Request-ID", id)
		ctx := context.WithValue(r.Context(), ctxRequestID, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// authMiddleware validates a JWT bearer token and stores the claims in the
// request context. Requests without a valid token receive 401.
func authMiddleware(tokenService *auth.TokenService) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, err := auth.BearerToken(r.Header.Get("Authorization"))
			if err != nil {
				writeError(w, r, http.StatusUnauthorized, CodeUnauthorized, "missing or invalid bearer token", false)
				return
			}
			claims, err := tokenService.Verify(token, time.Now().UTC())
			if err != nil {
				writeError(w, r, http.StatusUnauthorized, CodeUnauthorized, "token verification failed: "+err.Error(), false)
				return
			}
			ctx := context.WithValue(r.Context(), ctxClaims, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// agentAuthMiddleware validates the agent bearer token against the configured
// AGENT_TOKEN using a constant-time comparison.
func agentAuthMiddleware(agentToken string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, err := auth.BearerToken(r.Header.Get("Authorization"))
			if err != nil {
				writeError(w, r, http.StatusUnauthorized, CodeUnauthorized, "missing or invalid bearer token", false)
				return
			}
			if !auth.SecureEqual(token, agentToken) {
				writeError(w, r, http.StatusUnauthorized, CodeUnauthorized, "invalid agent token", false)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// loggingMiddleware records a structured log entry for every request.
func loggingMiddleware(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rw, r)
			logger.Info("http request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rw.status,
				"duration", time.Since(start).String(),
				"requestId", requestIDFromContext(r.Context()),
			)
		})
	}
}

// statusWriter captures the HTTP status code for logging.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// sendJSON serialises the body as JSON and writes it with the given status.
func sendJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

// readJSON decodes a JSON request body into v. Unknown fields are rejected to
// surface typos early, matching the API contract. The body size is capped.
func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("expected exactly one JSON document")
	}
	return nil
}

// requireScope checks that the authenticated principal holds the given scope.
func requireScope(w http.ResponseWriter, r *http.Request, scope string) (auth.Claims, bool) {
	claims, ok := claimsFromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, CodeUnauthorized, "not authenticated", false)
		return claims, false
	}
	if !claims.HasScope(scope) {
		writeError(w, r, http.StatusForbidden, CodeForbidden, "insufficient scope: "+scope, false)
		return claims, false
	}
	if projectID := r.PathValue("projectId"); projectID != "" && projectID != claims.ProjectID {
		writeError(w, r, http.StatusForbidden, CodeForbidden, "project access denied", false)
		return claims, false
	}
	return claims, true
}

// chain applies middlewares right-to-left so the first listed runs first.
func chain(h http.Handler, mws ...func(http.Handler) http.Handler) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}
