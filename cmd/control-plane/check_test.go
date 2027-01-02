package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ojoti/mianyuDocker/internal/config"
)

func TestDeploymentCheckDoesNotUseBusinessClient(t *testing.T) {
	for _, tt := range []struct {
		name, cidrs, denied string
		rpm                 int
	}{
		{"external subnet only", "192.0.2.0/24", "403 Forbidden", 600},
		{"one request per minute", "", "429 Too Many Requests", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/healthz":
					_, _ = w.Write([]byte(`{"status":"ok"}`))
				case "/readyz":
					_, _ = w.Write([]byte(`{"status":"ready"}`))
				case "/portal/", "/portal/portal.js", "/portal/portal.css":
				case "/oauth2/token":
					calls.Add(1)
					if tt.cidrs != "" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					_, _ = w.Write([]byte(`{"access_token":"token"}`))
				case "/api/v1/projects/p/environment-templates":
					calls.Add(1)
					_, _ = w.Write([]byte(`{"items":[{}]}`))
				case "/api/v1/projects/p/quota":
					calls.Add(1)
					w.WriteHeader(http.StatusTooManyRequests)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			cfg := config.ControlPlane{
				HTTPAddr: strings.TrimPrefix(srv.URL, "http://127.0.0.1"), APIProjectID: "p",
				ClientNetworks: tt.cidrs, ClientRPM: tt.rpm,
			}
			if err := check(cfg, "check-ready"); err != nil || calls.Load() != 0 {
				t.Fatalf("readiness used %d business calls: %v", calls.Load(), err)
			}
			for _, mode := range []string{"check", "smoke", "smoke-host"} {
				if err := check(cfg, mode); err == nil || !strings.Contains(err.Error(), tt.denied) {
					t.Fatalf("%s should honor the business client policy: %v", mode, err)
				}
			}
		})
	}
}

func TestDeploymentCheckRejectsBrokenServices(t *testing.T) {
	for _, path := range []string{"/healthz", "/readyz", "/assets/workspace.js", "/portal/portal.js"} {
		t.Run(path, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case path:
					w.WriteHeader(http.StatusServiceUnavailable)
				case "/healthz":
					_, _ = w.Write([]byte(`{"status":"ok"}`))
				case "/readyz":
					_, _ = w.Write([]byte(`{"status":"ready"}`))
				}
			}))
			defer srv.Close()
			c := checker{base: srv.URL, client: srv.Client()}
			err := c.run(config.ControlPlane{ConsolePassword: "enabled"}, "check-ready")
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("expected %s to block readiness, got %v", path, err)
			}
		})
	}
}

func TestProbeMatchesOnlyExpectedNginxRequest(t *testing.T) {
	for _, tt := range []struct {
		log string
		ok  bool
	}{
		{`ts "GET /?probe=smoke-d4 HTTP/1.1" 200 613`, true},
		{`ts "GET / HTTP/1.1" 200 613`, false},
		{`ts "GET /?probe=smoke-d4 HTTP/1.1" 500 613`, false},
		{`ts "GET /?probe=smoke-d401 HTTP/1.1" 200 613`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/env/logs" {
				t.Errorf("unexpected path %s", r.URL.Path)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []string{tt.log}})
		}))
		c := checker{base: srv.URL, client: srv.Client()}
		err := c.waitForProbe("/env", "smoke-d4", 0)
		srv.Close()
		if (err == nil) != tt.ok {
			t.Fatalf("%q: %v", tt.log, err)
		}
	}
}
