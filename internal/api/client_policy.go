package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/auth"
)

type clientPolicy struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Scopes    []string `json:"scopes"`
	CIDRs     []string `json:"cidrs"`
	RPM       int      `json:"rpm"`
	Enabled   bool     `json:"enabled"`
	Builtin   bool     `json:"builtin"`
	Hash      string   `json:"-"`
	TenantID  string   `json:"-"`
	ProjectID string   `json:"-"`
}

type requestLimits struct {
	mu     sync.Mutex
	minute int64
	counts map[string]int
}

func (l *requestLimits) take(key string, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	minute := time.Now().Unix() / 60
	if l.counts == nil || minute != l.minute {
		l.minute = minute
		l.counts = make(map[string]int)
	}
	if l.counts[key] >= limit || (l.counts[key] == 0 && len(l.counts) >= 50000) {
		return false
	}
	l.counts[key]++
	return true
}

func throttled(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "60")
	writeError(w, r, 429, CodeRateLimited, "request rate limit reached", true)
}

func remoteIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return host
}

func allowedSource(r *http.Request, cidrs []string) bool {
	if len(cidrs) == 0 {
		return true
	}
	ip, err := netip.ParseAddr(remoteIP(r))
	if err != nil {
		return false
	}
	for _, item := range cidrs {
		if prefix, err := netip.ParsePrefix(strings.TrimSpace(item)); err == nil && prefix.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}

func withinPolicy(scopes, allowed []string) bool {
	if len(scopes) == 0 {
		return false
	}
	for _, v := range scopes {
		if !slices.Contains(allowed, v) {
			return false
		}
	}
	return true
}

// Secrets are server-generated 256-bit random values, not human passwords.
func clientHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (s *Server) builtinClient() clientPolicy {
	scopes, _ := auth.AllowedScopes("")
	cidrs := []string{}
	if s.cfg.ClientNetworks != "" {
		cidrs = strings.Split(s.cfg.ClientNetworks, ",")
	}
	rpm := s.cfg.ClientRPM
	if rpm == 0 {
		rpm = 600
	}
	return clientPolicy{ID: s.cfg.APIClientID, Name: "初始客户端", Enabled: true, Builtin: true, Scopes: scopes, CIDRs: cidrs, RPM: rpm, Hash: clientHash(s.cfg.APIClientSecret), TenantID: s.cfg.APITenantID, ProjectID: s.cfg.APIProjectID}
}

func (s *Server) clientPolicy(ctx context.Context, id string) (clientPolicy, bool, error) {
	if id == s.cfg.APIClientID {
		return s.builtinClient(), true, nil
	}
	var p clientPolicy
	if s.store == nil || len(id) > 128 {
		return p, false, nil
	}
	err := s.store.Pool.QueryRow(ctx, `SELECT c.id,c.name,c.scopes,c.cidrs,c.rpm,c.enabled,c.secret_hash,c.tenant_id,c.project_id
		FROM api_clients c JOIN projects p ON p.id=c.project_id AND p.tenant_id=c.tenant_id JOIN tenants t ON t.id=c.tenant_id
		WHERE c.id=$3 AND p.status='ACTIVE' AND t.status='ACTIVE' AND ((c.tenant_id=$1 AND c.project_id=$2)
		OR EXISTS (SELECT 1 FROM commerce_partners WHERE project_id=c.project_id AND tenant_id=c.tenant_id))`,
		s.cfg.APITenantID, s.cfg.APIProjectID, id).
		Scan(&p.ID, &p.Name, &p.Scopes, &p.CIDRs, &p.RPM, &p.Enabled, &p.Hash, &p.TenantID, &p.ProjectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false, nil
	}
	return p, err == nil, err
}

func (s *Server) checkClient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := claimsFromContext(r.Context())
		if !ok {
			writeError(w, r, 403, CodeForbidden, "project not authorized", false)
			return
		}
		p, found, err := s.clientPolicy(r.Context(), c.Subject)
		if err != nil {
			s.failure(w, r, err)
			return
		}
		if !found || !p.Enabled || p.TenantID != c.TenantID || p.ProjectID != c.ProjectID || !withinPolicy(strings.Fields(c.Scope), p.Scopes) || !allowedSource(r, p.CIDRs) {
			writeError(w, r, 403, CodeForbidden, "client access denied", false)
			return
		}
		if !s.rates.take("api:"+c.Subject, p.RPM) {
			throttled(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
