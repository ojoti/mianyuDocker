package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ojoti/mianyuDocker/internal/auth"
	"github.com/ojoti/mianyuDocker/internal/config"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/scheduler"
	"github.com/ojoti/mianyuDocker/internal/store"
)

const projectPath = "/api/v1/projects/prj_demo"
const createPayload = `{"name":"test-web","templateId":"tpl_nginx","resources":{"requests":{"cpuMilli":500,"memoryMiB":512},"limits":{"cpuMilli":500,"memoryMiB":512,"pids":256}}}`

func testConfig() config.ControlPlane {
	return config.ControlPlane{
		APIClientID: "test", APIClientSecret: strings.Repeat("t", 32), JWTSecret: strings.Repeat("j", 64),
		APITenantID: "tnt_demo", APIProjectID: "prj_demo", AgentID: "local-node-1", AgentToken: strings.Repeat("a", 32),
		NodeOfflineAfter: time.Minute,
	}
}

func testDatabase(t *testing.T) *store.DB {
	t.Helper()
	db := emptyTestDatabase(t)
	for range 2 {
		if err := db.RunMigrations(t.Context(), "../../migrations"); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func emptyTestDatabase(t *testing.T) *store.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to run against PostgreSQL")
	}
	ctx := context.Background()
	base, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { base.Close(ctx) })
	name := identity.New("test")
	schema := pgx.Identifier{name}.Sanitize()
	if _, err := base.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := base.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	db, err := store.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

func request(h http.Handler, method, path, token, key, etag, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if path == "/oauth2/token" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("If-Match", etag)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func tokenFor(t *testing.T, h http.Handler, cfg config.ControlPlane) string {
	t.Helper()
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {cfg.APIClientID}, "client_secret": {cfg.APIClientSecret}}
	w := request(h, "POST", "/oauth2/token", "", "", "", form.Encode())
	var token tokenResponse
	if json.Unmarshal(w.Body.Bytes(), &token) != nil || token.AccessToken == "" {
		t.Fatal("invalid token response")
	}
	return token.AccessToken
}

func TestAuthAndInput(t *testing.T) {
	cfg := testConfig()
	h := NewServer(cfg, nil, auth.NewTokenService(cfg.JWTSecret), slog.New(slog.NewTextHandler(io.Discard, nil))).routes()
	token := tokenFor(t, h, cfg)
	for _, tc := range []struct {
		method, path, credential, key, body string
		expected                            int
	}{
		{"GET", projectPath + "/quota", cfg.AgentToken, "", "", 401},
		{"GET", "/openapi.yaml", "", "", "", 200},
		{"GET", "/api/v1/projects/another/quota", token, "", "", 403},
		{"POST", "/internal/v1/agents/register", token, "", "{}", 401},
		{"POST", projectPath + "/environments", token, "", createPayload, 400},
		{"POST", projectPath + "/environments", token, "k", `{"privileged":true}`, 400},
		{"POST", projectPath + "/environments", token, "k", createPayload + "{}", 400},
		{"POST", projectPath + "/environments", token, "k", `{"image":{"ref":"arbitrary"}}`, 403},
		{"POST", projectPath + "/environments", token, "k", `{"callback":{"webhookId":"not-registered"}}`, 422},
		{"PATCH", "/api/v1/environments/abc", token, "k", "{}", 428},
	} {
		w := request(h, tc.method, tc.path, tc.credential, tc.key, "", tc.body)
		if w.Code != tc.expected || w.Header().Get("X-Request-ID") == "" {
			t.Errorf("%s: got %d %s", tc.path, w.Code, w.Body)
		}
	}
}

func TestPostgresLifecycle(t *testing.T) {
	db := testDatabase(t)
	ctx := context.Background()
	cfg := testConfig()
	newHandler := func() http.Handler {
		return NewServer(cfg, db, auth.NewTokenService(cfg.JWTSecret), slog.Default()).routes()
	}
	h := newHandler()
	token := tokenFor(t, h, cfg)
	call := func(method, path, key, etag, body string, status int, out any) {
		t.Helper()
		credential := token
		if strings.HasPrefix(path, "/internal/") {
			credential = cfg.AgentToken
		}
		w := request(h, method, path, credential, key, etag, body)
		if w.Code != status {
			t.Fatalf("%s %s: expected %d got %d %s", method, path, status, w.Code, w.Body)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
	}
	agents := "/internal/v1/agents/"
	tasks := agents + cfg.AgentID + "/tasks/"
	create := projectPath + "/environments"
	call("GET", "/readyz", "", "", "", 503, nil)
	if err := db.RegisterNode(ctx, model.NodeRegistration{ID: "old-agent", Name: "retired", Capacity: model.NodeCapacity{CPUMilli: 2000, MemoryMiB: 2048}}); err != nil {
		t.Fatal(err)
	}
	call("POST", create, "one", "", createPayload, 503, nil)
	call("POST", agents+"register", "", "", `{"id":"local-node-1","name":"linux","advertiseAddress":"localhost","capacity":{"cpuMilli":2000,"memoryMiB":2048}}`, 204, nil)
	call("GET", "/readyz", "", "", "", 200, nil)
	call("GET", projectPath+"/environment-templates", "", "", "", 200, nil)
	for _, exposure := range []string{"PUBLIC", "PROJECT"} {
		if _, err := db.Pool.Exec(ctx, `UPDATE environment_templates SET ports=jsonb_set(ports,'{0,exposure}',to_jsonb($1::text)) WHERE id='tpl_nginx'`, exposure); err != nil {
			t.Fatal(err)
		}
		if exposure == "PUBLIC" {
			call("POST", create, "disabled", "", createPayload, 403, nil)
		}
	}
	call("POST", create, "disk", "", strings.ReplaceAll(createPayload, `"cpuMilli"`, `"ephemeralDiskGiB":1,"cpuMilli"`), 422, nil)
	var group sync.WaitGroup
	responses := make([]*httptest.ResponseRecorder, 20)
	for i := range responses {
		group.Add(1)
		go func() { defer group.Done(); responses[i] = request(h, "POST", create, token, "one", "", createPayload) }()
	}
	group.Wait()
	for i, w := range responses {
		if w.Code != 202 || !bytes.Equal(responses[0].Body.Bytes(), w.Body.Bytes()) || w.Header().Get("Operation-Location") == "" {
			t.Fatalf("replay %d: %d %s", i, w.Code, w.Body)
		}
	}
	var a store.Accepted
	if err := json.Unmarshal(responses[0].Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	call("POST", create, "one", "", strings.Replace(createPayload, "test-web", "another", 1), 409, nil)
	path := "/api/v1/environments/" + a.EnvironmentID
	lease := func(action string) model.AgentTask {
		t.Helper()
		var task model.AgentTask
		call("POST", tasks+"lease", "", "", "", 200, &task)
		if task.Action != action || task.Spec.ResolvedImage == "" || len(task.Spec.Ports) == 0 {
			t.Fatalf("unexpected task: %+v", task)
		}
		return task
	}
	finish := func(task model.AgentTask, phase string) {
		t.Helper()
		body := fmt.Sprintf(`{"leaseToken":%q,"success":true,"phase":%q}`, task.LeaseToken, phase)
		call("POST", tasks+task.ID+"/result", "", "", body, 204, nil)
		call("POST", tasks+task.ID+"/result", "", "", body, 204, nil)
		var op model.Operation
		call("GET", "/api/v1/operations/"+task.ID, "", "", "", 200, &op)
		if op.Status != "SUCCEEDED" {
			t.Fatal(op.Status)
		}
	}
	quota := func(cpu int64) {
		t.Helper()
		var q model.QuotaResponse
		call("GET", projectPath+"/quota", "", "", "", 200, &q)
		if q.Reserved.CPUMilli != cpu {
			t.Fatalf("quota: %+v", q)
		}
	}
	quota(500)
	task := lease("CREATE")
	call("POST", tasks+"lease", "", "", "", 204, nil)
	h = newHandler()
	call("POST", tasks+task.ID+"/result", "", "", `{"leaseToken":"stale","phase":"RUNNING","success":true}`, 404, nil)
	call("POST", tasks+task.ID+"/progress", "", "", fmt.Sprintf(`{"leaseToken":%q,"phase":"PULLING_IMAGE","progress":30}`, task.LeaseToken), 204, nil)
	finish(task, "RUNNING")
	var e model.Environment
	call("GET", path, "", "", "", 200, &e)
	if e.Status.Phase != "RUNNING" || e.Status.ExpiresAt == nil || e.Spec.ResolvedImage == "" {
		t.Fatalf("incomplete environment: %+v", e)
	}
	patch := `{"resources":{"requests":{"cpuMilli":1000},"limits":{"cpuMilli":1000}},"lifecycle":{"ttlSeconds":3600}}`
	call("PATCH", path, "resize", `"revision-2"`, patch, 412, nil)
	call("PATCH", path, "resize", `"revision-1"`, patch, 202, nil)
	call("PATCH", path, "resize", `"revision-1"`, patch, 202, nil)
	quota(1000)
	task = lease("UPDATE")
	if task.Revision != 2 || task.Spec.Lifecycle.TTLSeconds != 3600 || task.Spec.Resources.Limits.MemoryMiB != 512 {
		t.Fatal("patch lost spec fields")
	}
	finish(task, "RUNNING")
	call("POST", path+"/actions/stop", "stop", "", `{"gracePeriodSeconds":7}`, 202, nil)
	task = lease("STOP")
	if task.Spec.Lifecycle.StopGracePeriodSeconds != 7 {
		t.Fatal("stop grace not applied")
	}
	finish(task, "STOPPED")
	quota(1000)
	call("POST", path+"/actions/start", "start", "", "", 202, nil)
	finish(lease("START"), "RUNNING")
	call("POST", path+"/actions/restart", "restart", "", "", 202, nil)
	finish(lease("RESTART"), "RUNNING")
	call("GET", path+"/events", "", "", "", 200, nil)
	call("DELETE", path, "delete", "", "", 202, nil)
	finish(lease("DELETE"), "DELETED")
	call("DELETE", path, "delete", "", "", 202, nil)
	quota(0)
	call("POST", create, "two", "", createPayload, 202, &a)
	task = lease("CREATE")
	call("POST", tasks+task.ID+"/result", "", "", fmt.Sprintf(`{"leaseToken":%q,"cleaned":true,"error":{"code":"IMAGE_PULL_FAILED","retryable":true}}`, task.LeaseToken), 204, nil)
	quota(0)
	call("POST", "/api/v1/operations/"+task.ID+"/actions/retry", "retry", "", "", 202, nil)
	finish(lease("CREATE"), "RUNNING")
	if _, err := db.Pool.Exec(ctx, `UPDATE environments SET created_at=now()-interval '2 days', expires_at=now()-interval '1 day' WHERE id=$1`, a.EnvironmentID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.Reconcile(ctx, cfg.NodeOfflineAfter); err != nil {
			t.Fatal(err)
		}
	}
	finish(lease("DELETE"), "DELETED")
	quota(0)
	call("POST", tasks+"lease", "", "", "", 204, nil)
}

func TestDocumentedRequests(t *testing.T) {
	db := testDatabase(t)
	cfg := testConfig()
	if err := db.RegisterNode(t.Context(), model.NodeRegistration{
		ID: cfg.AgentID, Name: "test-node", Capacity: model.NodeCapacity{CPUMilli: 4000, MemoryMiB: 4096},
	}); err != nil {
		t.Fatal(err)
	}
	h := NewServer(cfg, db, auth.NewTokenService(cfg.JWTSecret), slog.New(slog.NewTextHandler(io.Discard, nil))).routes()
	token := tokenFor(t, h, cfg)
	example := func(file, heading string) string {
		t.Helper()
		doc, err := os.ReadFile("../../" + file)
		if err != nil {
			t.Fatal(err)
		}
		_, section, ok := strings.Cut(string(doc), heading)
		if !ok {
			t.Fatalf("missing %s", heading)
		}
		_, section, _ = strings.Cut(section, "```json")
		data, _, _ := strings.Cut(section, "```")
		if !json.Valid([]byte(data)) {
			t.Fatalf("invalid JSON after %s", heading)
		}
		return data
	}
	const guide = "docs/api/environment-api.md"
	for _, body := range []string{example("README.md", "## 创建示例"), example(guide, "### 4.1 请求")} {
		w := request(h, "POST", projectPath+"/environments", token, identity.New("example"), "", body)
		if w.Code != 202 {
			t.Fatalf("documented create: %d %s", w.Code, w.Body)
		}
		task, err := db.LeaseTask(t.Context(), cfg.AgentID, time.Now().Add(-time.Minute))
		if err != nil || task == nil {
			t.Fatalf("task: %v", err)
		}
		result := &model.TaskResult{Success: true, Phase: "RUNNING", LeaseToken: task.LeaseToken}
		if err := db.ReportTask(t.Context(), cfg.AgentID, task.ID, task.LeaseToken, nil, result); err != nil {
			t.Fatal(err)
		}
		if task.Spec.Name == "order-service-dev" {
			w = request(h, "PATCH", w.Header().Get("Location"), token, "doc-resize", `"revision-1"`, example(guide, "## 8. 更新环境"))
			if w.Code != 202 {
				t.Fatalf("documented patch: %d %s", w.Code, w.Body)
			}
		}
	}
}

func TestWebhookOutbox(t *testing.T) {
	db := testDatabase(t)
	ctx := context.Background()
	cfg := testConfig()
	cfg.WebhookID = "wh-demo"
	cfg.ConsolePassword = identity.New("pw")
	cfg.WebhookSecret = strings.Repeat("s", 32)
	var attempts int
	var first string
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mac := hmac.New(sha256.New, []byte(cfg.WebhookSecret))
		mac.Write([]byte(r.Header.Get("X-Webhook-Timestamp") + "."))
		mac.Write(b)
		if r.Header.Get("X-Webhook-Signature") != "v1="+hex.EncodeToString(mac.Sum(nil)) {
			t.Error("signature mismatch")
		}
		var event struct {
			EventID  string `json:"eventId"`
			Revision int    `json:"resourceRevision"`
		}
		if json.Unmarshal(b, &event) != nil || event.EventID == "" || event.EventID != r.Header.Get("X-Webhook-Event-ID") || event.Revision < 1 {
			t.Error("event mismatch")
		}
		attempts++
		if attempts == 1 {
			first = event.EventID
			w.WriteHeader(503)
			return
		}
		if first != event.EventID {
			t.Error("event ID changed")
		}
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	cfg.WebhookURL = receiver.URL
	if err := scheduler.RegisterWebhook(ctx, db, cfg); err != nil {
		t.Fatal(err)
	}
	if err := db.RegisterNode(ctx, model.NodeRegistration{ID: cfg.AgentID, Name: "node", Capacity: model.NodeCapacity{CPUMilli: 500, MemoryMiB: 512}}); err != nil {
		t.Fatal(err)
	}
	h := NewServer(cfg, db, auth.NewTokenService(cfg.JWTSecret), slog.Default()).routes()
	payload := strings.Replace(createPayload, `"name":`, `"callback":{"webhookId":"wh-demo"},"name":`, 1)
	w := request(h, "POST", projectPath+"/environments", tokenFor(t, h, cfg), "webhook", "", payload)
	if w.Code != 202 {
		t.Fatal(w.Body)
	}
	for i := 0; i < 2; i++ {
		if found, err := scheduler.Deliver(ctx, db, cfg, receiver.Client()); err != nil || !found {
			t.Fatalf("delivery: %v %v", found, err)
		}
		if i == 0 {
			if _, err := db.Pool.Exec(ctx, `UPDATE outbox_events SET available_at=now() WHERE status='PENDING'`); err != nil {
				t.Fatal(err)
			}
		}
	}
	var count int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries WHERE started_at=created_at AND finished_at>=started_at
		AND ((status='SUCCEEDED' AND response_status=204) OR (status='FAILED' AND response_status=503 AND next_attempt_at>finished_at))`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("deliveries: %d %v", count, err)
	}
	login := browserRequest(h, "POST", "/console/login", fmt.Sprintf(`{"username":"admin","password":%q}`, cfg.ConsolePassword), nil, "")
	if login.Code != 204 {
		t.Fatal(login.Body)
	}
	cookie := login.Result().Cookies()[0]
	path := "/console/api/v1/admin/deliveries/" + first + "/replay"
	for _, status := range []int{202, 409} {
		w := browserRequest(h, "POST", path, `{"attempts":2}`, cookie, "")
		if w.Code != status {
			t.Fatal(w.Code, w.Body)
		}
	}
	if found, err := scheduler.Deliver(ctx, db, cfg, receiver.Client()); err != nil || !found {
		t.Fatal(found, err)
	}
	if w := browserRequest(h, "POST", path, `{"attempts":2}`, cookie, ""); w.Code != 409 {
		t.Fatal("stale replay accepted", w.Code)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT count(DISTINCT attempt) FROM webhook_deliveries WHERE outbox_event_id=$1`, first).Scan(&count); err != nil || count != 3 {
		t.Fatal(count, err)
	}
}
