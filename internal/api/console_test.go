package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mianyu-cloud/mianyu-docker/internal/auth"
	"github.com/mianyu-cloud/mianyu-docker/internal/config"
	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

func consoleHandler(cfg config.ControlPlane, db *store.DB) http.Handler {
	return NewServer(cfg, db, auth.NewTokenService(cfg.JWTSecret), slog.New(slog.NewTextHandler(io.Discard, nil))).routes()
}

func browserRequest(h http.Handler, method, path, body string, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-Mianyu-Console", "1")
	r.Header.Set("Origin", origin)
	r.Header.Set("Idempotency-Key", identity.New("test"))
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestConsoleSession(t *testing.T) {
	cfg := testConfig()
	disabled := consoleHandler(cfg, nil)
	for _, path := range []string{"/", "/assets/console.js", "/console/login"} {
		if w := request(disabled, "GET", path, "", "", "", ""); w.Code != 404 {
			t.Fatalf("console must be disabled: %s", path)
		}
	}
	cfg.ConsolePassword = identity.New("password")
	cfg.PublicBaseURL = "https://example.com"
	h := consoleHandler(cfg, nil)
	for path, mime := range map[string]string{
		"/": "text/html", "/assets/console.css": "text/css", "/assets/mark.png": "image/png",
		"/assets/icons.svg": "image/svg+xml", "/assets/console.js": "text/javascript",
		"/assets/views.js": "text/javascript", "/assets/details.js": "text/javascript",
		"/assets/forms.js": "text/javascript", "/assets/core.js": "text/javascript",
	} {
		w := request(h, "GET", path, "", "", "", "")
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), mime) || w.Body.Len() == 0 ||
			w.Header().Get("Content-Security-Policy") == "" || strings.Contains(w.Body.String(), cfg.ConsolePassword) {
			t.Errorf("asset %s: %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
	}
	const login, overview = "/console/login", "/console/api/v1/overview"
	body := fmt.Sprintf(`{"username":"admin","password":%q}`, cfg.ConsolePassword)
	if w := request(h, "POST", login, "", "", "", body); w.Code != 403 {
		t.Fatal("missing console header")
	}
	for _, origin := range []string{"https://other.example", "http://example.com", "null"} {
		if w := browserRequest(h, "POST", login, body, nil, origin); w.Code != 403 {
			t.Errorf("accepted origin %s", origin)
		}
	}
	for _, invalid := range []string{cfg.APIClientSecret, cfg.AgentToken, cfg.JWTSecret} {
		w := browserRequest(h, "POST", login, strings.Replace(body, cfg.ConsolePassword, invalid, 1), nil, cfg.PublicBaseURL)
		if w.Code != 401 || len(w.Result().Cookies()) != 0 {
			t.Fatal("accepted non-console credential")
		}
	}
	if w := browserRequest(h, "GET", overview, "", nil, ""); w.Code != 401 {
		t.Fatal("unauthenticated overview")
	}
	w := browserRequest(h, "POST", login, body, nil, cfg.PublicBaseURL)
	if w.Code != 204 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("login %d %s", w.Code, w.Body)
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/console/" || cookie.MaxAge != 3600 {
		t.Fatal("incorrect session cookie attributes")
	}
	if w := browserRequest(h, "GET", "/api/v1/overview", "", cookie, ""); w.Code != 401 {
		t.Fatal("console session granted OAuth access")
	}
	if w := browserRequest(h, "GET", "/console/api/v1/projects/other/operations", "", cookie, ""); w.Code != 403 {
		t.Fatal("wrong project granted")
	}
	if w := browserRequest(h, "GET", overview, "", cookie, "https://other.example"); w.Code != 403 {
		t.Fatal("accepted cross-origin request")
	}
	w = browserRequest(h, "POST", "/console/logout", "", cookie, cfg.PublicBaseURL)
	if w.Code != 204 || w.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("failed to remove session")
	}
	if w = browserRequest(h, "GET", overview, "", cookie, ""); w.Code != 401 {
		t.Fatal("session not invalidated")
	}
}

func TestConsoleExpiryAndThrottle(t *testing.T) {
	s := consoleSessions{active: make(map[string]time.Time)}
	now := time.Now()
	id, _ := s.login(true, now.Add(-2*time.Hour))
	if s.check(id, false) {
		t.Fatal("expired session accepted")
	}
	for range 10 {
		if _, status := s.login(false, now); status != 401 {
			t.Fatal(status)
		}
	}
	if _, status := s.login(true, now); status != 429 {
		t.Fatal("no throttling")
	}
	if _, status := s.login(true, now.Add(time.Minute)); status != 204 {
		t.Fatal("throttle never expired")
	}
}

func TestOverviewAndOperations(t *testing.T) {
	db := testDatabase(t)
	cfg := testConfig()
	cfg.ConsolePassword = identity.New("password")
	h := consoleHandler(cfg, db)
	w := browserRequest(h, "POST", "/console/login", fmt.Sprintf(`{"username":"admin","password":%q}`, cfg.ConsolePassword), nil, "")
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
	cookie := w.Result().Cookies()[0]
	token := tokenFor(t, h, cfg)
	get := func(path string, status int, dest any) {
		t.Helper()
		w := request(h, "GET", path, token, "", "", "")
		if w.Code != status {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		if dest != nil {
			if err := json.Unmarshal(w.Body.Bytes(), dest); err != nil {
				t.Fatal(err)
			}
		}
	}
	const overview = "/api/v1/overview"
	var info struct {
		ProjectID string
		Reserved  model.Quota
		Node      struct {
			Status      string
			Allocatable model.NodeCapacity
		}
	}
	get(overview, 200, &info)
	if info.Node.Status != "UNREGISTERED" || info.ProjectID != cfg.APIProjectID {
		t.Fatal(info)
	}
	if err := db.RegisterNode(t.Context(), model.NodeRegistration{ID: cfg.AgentID, Name: "ci", Capacity: model.NodeCapacity{CPUMilli: 3000, MemoryMiB: 4096}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two", "three"} {
		w := browserRequest(h, "POST", "/console"+projectPath+"/environments", strings.Replace(createPayload, "test-web", name, 1), cookie, "")
		if w.Code != 202 {
			t.Fatalf("console create %d: %s", w.Code, w.Body)
		}
	}
	get(overview, 200, &info)
	if info.Node.Status != "READY" || info.Node.Allocatable.CPUMilli != 3000 || info.Reserved.Environments != 3 {
		t.Fatal(info)
	}
	if _, err := db.Pool.Exec(t.Context(), `UPDATE operations SET created_at=now(); UPDATE nodes SET last_heartbeat_at=now()-interval '5 minutes'`); err != nil {
		t.Fatal(err)
	}
	get(overview, 200, &info)
	if info.Node.Status != "UNREACHABLE" {
		t.Fatal(info)
	}
	const history = projectPath + "/operations"
	var page struct {
		Items      []model.Operation
		NextCursor string
	}
	get(history+"?limit=2&status=QUEUED", 200, &page)
	if len(page.Items) != 2 || page.NextCursor != page.Items[1].ID || page.Items[0].EnvironmentName == "" {
		t.Fatal(page)
	}
	cursor := page.NextCursor
	get(history+"?limit=2&cursor="+cursor, 200, &page)
	if len(page.Items) != 1 || page.Items[0].ID >= cursor || page.NextCursor != "" {
		t.Fatal(page)
	}
	get(history+"?environmentId="+page.Items[0].ResourceID, 200, &page)
	if len(page.Items) != 1 {
		t.Fatal(page)
	}
	get(history+"?status=FAILED", 200, &page)
	if len(page.Items) != 0 {
		t.Fatal(page)
	}
	for _, query := range []string{"?cursor=unknown", "?limit=0", "?limit=201", "?status=invalid"} {
		get(history+query, 400, nil)
	}
	get("/api/v1/projects/other/operations", 403, nil)
	other, _, err := auth.NewTokenService(cfg.JWTSecret).Issue("other", cfg.APITenantID, "other", []string{"environment:read"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	token = other
	get(overview, 403, nil)
	get("/api/v1/projects/other/operations?cursor="+cursor, 403, nil)
	get("/api/v1/projects/other/operations", 403, nil)
	if _, _, err := db.ListOperations(t.Context(), cfg.APITenantID, "other", "", "", cursor, 10); err != store.ErrInvalid {
		t.Fatal("accepted cross-project cursor", err)
	}
	if items, _, err := db.ListOperations(t.Context(), cfg.APITenantID, "other", "", "", "", 10); err != nil || len(items) != 0 {
		t.Fatal("cross-project data returned")
	}
}

func TestConsoleBrowser(t *testing.T) {
	if os.Getenv("TEST_CONSOLE_BROWSER") == "" {
		t.Skip("set TEST_CONSOLE_BROWSER to a Chrome executable and install playwright-core")
	}
	db := testDatabase(t)
	cfg := testConfig()
	cfg.ConsolePassword, cfg.AgentToken = identity.New("password"), identity.New("agent")
	server := httptest.NewServer(consoleHandler(cfg, db))
	defer server.Close()
	cmd := exec.CommandContext(t.Context(), "node", "../../scripts/console-test.cjs", server.URL)
	cmd.Env = append(os.Environ(), "TEST_CONSOLE_PASSWORD="+cfg.ConsolePassword, "TEST_AGENT_TOKEN="+cfg.AgentToken)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Log(string(out))
}
