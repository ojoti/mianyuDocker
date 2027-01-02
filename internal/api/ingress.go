package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
	"golang.org/x/crypto/acme/autocert"
)

type ingressConfig struct {
	addr, contact, zone, cache string
	nodes                      map[string]netip.Addr
}

var dnsPart = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func validDomain(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	for _, part := range strings.Split(host, ".") {
		if !dnsPart.MatchString(part) {
			return false
		}
	}
	return true
}

func (i ingressConfig) permits(host string) bool {
	return i.zone != "" && validDomain(host) && strings.HasSuffix(host, "."+i.zone)
}

func readIngress(public bool) (ingressConfig, error) {
	cfg := ingressConfig{addr: os.Getenv("MIANYU_INGRESS_ADDR")}
	if cfg.addr == "" {
		return cfg, nil
	}
	cfg.zone = strings.ToLower(os.Getenv("MIANYU_INGRESS_ZONE"))
	cfg.contact = os.Getenv("MIANYU_INGRESS_CONTACT")
	cfg.cache = os.Getenv("MIANYU_INGRESS_CACHE")
	if !public || !validDomain(cfg.zone) || !filepath.IsAbs(cfg.cache) || !strings.Contains(cfg.contact, "@") || os.Getenv("MIANYU_INGRESS_ACCEPT_TOS") != "true" {
		return ingressConfig{}, errors.New("HTTPS ingress requires public ports, zone, contact, absolute certificate cache and explicit ACME terms acceptance")
	}
	cfg.nodes = map[string]netip.Addr{}
	for _, item := range strings.Split(os.Getenv("MIANYU_INGRESS_BACKENDS"), ",") {
		id, raw, _ := strings.Cut(strings.TrimSpace(item), "=")
		ip, err := netip.ParseAddr(raw)
		if err != nil || id == "" || !ip.IsGlobalUnicast() || ip.Zone() != "" || cfg.nodes[id].IsValid() {
			return ingressConfig{}, errors.New("invalid HTTPS upstream mapping")
		}
		cfg.nodes[id] = ip
	}
	return cfg, nil
}

func (s *Server) editRoute(w http.ResponseWriter, r *http.Request) {
	c, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := s.store.BeginTx(ctx)
	if err != nil {
		s.failure(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	host := r.PathValue("host")
	action := "ROUTE_DELETE"
	if r.Method == "DELETE" {
		var tag pgconn.CommandTag
		tag, err = tx.Exec(ctx, `DELETE FROM ingress_routes WHERE hostname=$1 AND tenant_id=$2 AND project_id=$3`, host, c.TenantID, c.ProjectID)
		if err == nil && tag.RowsAffected() != 1 {
			err = store.ErrConflict
		}
	} else {
		action = "ROUTE_BIND"
		var input struct {
			Hostname    string `json:"hostname"`
			Environment string `json:"environmentId"`
			Port        string `json:"port"`
		}
		if readJSON(w, r, &input) != nil {
			s.failure(w, r, store.ErrInvalid)
			return
		}
		host = strings.ToLower(strings.TrimSpace(input.Hostname))
		if !s.ingress.permits(host) || !s.cfg.AllowPublicPorts {
			s.failure(w, r, store.ErrCapability)
			return
		}
		var node string
		err = tx.QueryRow(ctx, `SELECT e.node_id FROM environments e JOIN environment_specs p ON p.environment_id=e.id AND p.revision=e.revision
			WHERE e.tenant_id=$1 AND e.project_id=$2 AND e.id=$3 AND e.phase IN ('RUNNING','STOPPED') AND e.expires_at>now()
			AND EXISTS(SELECT 1 FROM jsonb_array_elements(p.spec->'ports') v WHERE v->>'name'=$4 AND v->>'protocol'='TCP' AND v->>'exposure'='PUBLIC')
			FOR UPDATE OF e`, c.TenantID, c.ProjectID, input.Environment, input.Port).Scan(&node)
		if err == nil && !s.ingress.nodes[node].IsValid() {
			err = store.ErrCapability
		}
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO ingress_routes(hostname,tenant_id,project_id,environment_id,port_name) VALUES ($1,$2,$3,$4,$5)`, host, c.TenantID, c.ProjectID, input.Environment, input.Port)
			var conflict *pgconn.PgError
			if errors.As(err, &conflict) && conflict.Code == "23505" {
				err = store.ErrConflict
			}
		}
	}
	if err == nil {
		err = s.toolAudit(ctx, tx, c, action, host, remoteIP(r))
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

func (s *Server) upstream(ctx context.Context, host string) (*url.URL, error) {
	if !s.cfg.AllowPublicPorts || !s.ingress.permits(host) {
		return nil, store.ErrForbidden
	}
	var node, name string
	var ports []model.Endpoint
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := s.store.Pool.QueryRow(ctx, `SELECT e.node_id,d.port_name,e.endpoints FROM ingress_routes d JOIN environments e ON e.id=d.environment_id
		JOIN nodes n ON n.id=e.node_id JOIN projects p ON p.id=e.project_id JOIN tenants t ON t.id=e.tenant_id
		WHERE d.hostname=$1 AND e.phase='RUNNING' AND e.desired_state='RUNNING' AND e.observed_revision=e.revision AND e.expires_at>now()
		AND t.status='ACTIVE' AND p.status='ACTIVE' AND n.status IN ('READY','DRAINING') AND n.last_heartbeat_at>$2
		AND NOT EXISTS(SELECT 1 FROM commerce_status cs WHERE cs.environment_id=e.id AND cs.suspension<>'')`,
		host, time.Now().Add(-s.cfg.NodeOfflineAfter)).Scan(&node, &name, &ports)
	if err != nil {
		return nil, err
	}
	ip := s.ingress.nodes[node]
	for _, p := range ports {
		if ip.IsValid() && p.Name == name && p.Exposure == "PUBLIC" && p.Protocol == "TCP" && p.HostPort >= 1024 && p.HostPort <= 65535 {
			return &url.URL{Scheme: "http", Host: net.JoinHostPort(ip.String(), strconv.Itoa(p.HostPort))}, nil
		}
	}
	return nil, store.ErrCapability
}

func (s *Server) ingressServer() *http.Server {
	cfg := s.ingress
	m := &autocert.Manager{Cache: autocert.DirCache(cfg.cache), Email: cfg.contact, Prompt: autocert.AcceptTOS,
		HostPolicy: func(ctx context.Context, host string) error {
			_, err := s.upstream(ctx, strings.ToLower(host))
			return err
		}}
	transport := &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		ResponseHeaderTimeout: 20 * time.Second, DisableKeepAlives: true}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if r.TLS == nil || !strings.EqualFold(r.TLS.ServerName, host) || r.Method == "CONNECT" || r.URL.IsAbs() {
			http.NotFound(w, r)
			return
		}
		dst, err := s.upstream(r.Context(), host)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		proxy := httputil.ReverseProxy{Transport: transport, Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(dst)
			p.Out.Host = host
			p.SetXForwarded()
		}}
		proxy.ServeHTTP(w, r)
	})
	return &http.Server{Addr: cfg.addr, Handler: handler, TLSConfig: m.TLSConfig(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
}
