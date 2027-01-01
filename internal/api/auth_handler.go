package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/mianyu-cloud/mianyu-docker/internal/auth"
)

// tokenResponse is the standard OAuth 2.0 client-credentials token response.
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
	Scope       string `json:"scope"`
}

func (h *Server) issueToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, r, http.StatusMethodNotAllowed, CodeValidationError, "method not allowed", false)
		return
	}
	contentType := r.Header.Get("Content-Type")
	if !strings.Contains(contentType, "application/x-www-form-urlencoded") {
		writeError(w, r, http.StatusBadRequest, CodeValidationError, "content-type must be application/x-www-form-urlencoded", false)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		writeError(w, r, http.StatusBadRequest, CodeValidationError, "invalid form data", false)
		return
	}
	grantType := r.PostForm.Get("grant_type")
	if grantType != "client_credentials" {
		writeError(w, r, http.StatusBadRequest, CodeValidationError, "unsupported_grant_type: only client_credentials is supported", false)
		return
	}
	clientID := r.PostForm.Get("client_id")
	clientSecret := r.PostForm.Get("client_secret")
	if clientID == "" || clientSecret == "" {
		writeError(w, r, http.StatusUnauthorized, CodeUnauthorized, "invalid_client: client_id and client_secret are required", false)
		return
	}
	if !h.rates.take("token:"+remoteIP(r), 120) {
		throttled(w, r)
		return
	}
	policy, found, err := h.clientPolicy(r.Context(), clientID)
	if err != nil {
		h.failure(w, r, err)
		return
	}
	if !found || !policy.Enabled || !auth.SecureEqual(clientHash(clientSecret), policy.Hash) {
		writeError(w, r, http.StatusUnauthorized, CodeUnauthorized, "invalid_client: credentials mismatch", false)
		return
	}
	if !allowedSource(r, policy.CIDRs) {
		writeError(w, r, 403, CodeForbidden, "source address not allowed", false)
		return
	}
	requestedScope := r.PostForm.Get("scope")
	if strings.TrimSpace(requestedScope) == "" {
		requestedScope = strings.Join(policy.Scopes, " ")
	}
	scopes, err := auth.AllowedScopes(requestedScope)
	if err != nil || !withinPolicy(scopes, policy.Scopes) {
		writeError(w, r, http.StatusBadRequest, CodeValidationError, "invalid_scope: not granted to this client", false)
		return
	}
	now := time.Now().UTC()
	token, _, err := h.tokenService.Issue(clientID, h.cfg.APITenantID, h.cfg.APIProjectID, scopes, now)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, CodeRuntimeUnavailable, "failed to issue token", false)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	sendJSON(w, http.StatusOK, tokenResponse{
		AccessToken: token,
		TokenType:   "Bearer",
		ExpiresIn:   3600,
		Scope:       strings.Join(scopes, " "),
	})
}
