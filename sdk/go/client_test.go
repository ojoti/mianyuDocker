package mianyu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCrossLanguageClients(t *testing.T) {
	for _, lang := range []string{"go", "python", "php"} {
		t.Run(lang, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var tokens, requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/oauth2/token" {
					if r.Method != "POST" || r.PostFormValue("grant_type") != "client_credentials" ||
						r.PostFormValue("client_id") != "demo" || r.PostFormValue("client_secret") != "mock+secret&" {
						t.Error("bad OAuth form")
					}
					tokens.Add(1)
					fmt.Fprint(w, `{"access_token":"mock-token","expires_in":3600}`)
					return
				}
				if r.Header.Get("Authorization") != "Bearer mock-token" {
					t.Error("missing bearer token")
				}
				requests.Add(1)
				key := r.Header.Get("Idempotency-Key")
				var body JSON
				if r.Method == "POST" || r.Method == "PATCH" {
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
				}
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v1/projects/prj_demo/environments":
					if body["name"] != "demo" || key != "key1" {
						t.Error("bad create")
					}
					w.WriteHeader(202)
					fmt.Fprint(w, `{"operationId":"op_1","environmentId":"env_1"}`)
				case "GET /api/v1/operations/op_1":
					fmt.Fprint(w, `{"status":"SUCCEEDED"}`)
				case "PATCH /api/v1/environments/env_1":
					if key != "key2" || r.Header.Get("If-Match") != `"revision-2"` {
						t.Error("bad update headers")
					}
					fmt.Fprint(w, `{"operationId":"op_2"}`)
				case "POST /api/v1/projects/prj_demo/orders/abc/renew":
					if key != "key3" || body["days"] != float64(30) {
						t.Error("bad renewal")
					}
					fmt.Fprint(w, `{"expiresAt":"2027-02-10T12:00:00Z"}`)
				case "POST /api/v1/projects/prj_demo/sso":
					if key != "" || body["userId"] != "alex" {
						t.Error("bad sso")
					}
					fmt.Fprint(w, `{"url":"https://example.invalid/portal/"}`)
				case "GET /api/v1/environments/not-found":
					w.WriteHeader(404)
					fmt.Fprint(w, `{"error":{"code":"ENVIRONMENT_NOT_FOUND"},"requestId":"req-404"}`)
				case "GET /api/v1/environments/redirect":
					http.Redirect(w, r, "/unexpected", 302)
				default:
					t.Error("unexpected request", r.URL)
					w.WriteHeader(500)
				}
			}))
			defer srv.Close()
			if lang == "go" {
				checkGoClient(t, ctx, srv.URL)
			} else {
				binary, args := "php", []string{"-n", "../php/test.php", srv.URL}
				if lang == "python" {
					binary, args = "python3", []string{"-B", "../python/test_client.py", srv.URL}
					if _, err := exec.LookPath(binary); err != nil || runtime.GOOS == "windows" {
						binary = "python"
					}
				}
				if _, err := exec.LookPath(binary); err != nil {
					t.Skip("not installed:", binary)
				}
				out, err := exec.CommandContext(ctx, binary, args...).CombinedOutput()
				if err != nil {
					t.Fatalf("SDK failed: %s %v", out, err)
				}
			}
			if requests.Load() != 7 || tokens.Load() != 1 {
				t.Fatalf("expected 7 requests and reuse of 1 token, got %d and %d", requests.Load(), tokens.Load())
			}
		})
	}
}

func checkGoClient(t *testing.T, ctx context.Context, url string) {
	t.Helper()
	c, err := New(url, "prj_demo", "demo", "mock+secret&")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Create(ctx, JSON{}, ""); err == nil {
		t.Fatal("missing key accepted")
	}
	if _, err := c.Environment(ctx, "../"); err == nil {
		t.Fatal("path accepted")
	}
	created, err := c.Create(ctx, JSON{"name": "demo"}, "key1")
	if err != nil {
		t.Fatal(err)
	}
	if op, err := c.Wait(ctx, created["operationId"].(string)); err != nil || op["status"] != "SUCCEEDED" {
		t.Fatal("wait", err)
	}
	if _, err := c.Change(ctx, "env_1", "update", JSON{}, "key2", 2); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Renew(ctx, "abc", 30, "key3"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SSO(ctx, "alex"); err != nil {
		t.Fatal(err)
	}
	for id, status := range map[string]int{"not-found": 404, "redirect": 302} {
		_, err := c.Environment(ctx, id)
		var failure *APIError
		if !errors.As(err, &failure) || failure.Status != status || status == 404 && failure.RequestID != "req-404" ||
			strings.Contains(err.Error(), "mock-token") {
			t.Error("bad API error", err)
		}
	}
}

func TestInvalidOrigin(t *testing.T) {
	for _, origin := range []string{"https://user:pass@example.org", "https://example.org/api", "http://example.org", "http://127.0.0.1@network.invalid"} {
		if _, err := New(origin, "prj_demo", "id", "secret"); err == nil {
			t.Error("rejected origin required", origin)
		}
	}
}
