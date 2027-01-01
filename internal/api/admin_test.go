package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
	"github.com/pquerna/otp/totp"
)

func TestConsoleOTP(t *testing.T) {
	cfg := testConfig()
	cfg.ConsolePassword = identity.New("password")
	cfg.ConsoleTOTP = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	h := consoleHandler(cfg, nil)
	login := func(code string) int {
		return browserRequest(h, "POST", "/console/login", fmt.Sprintf(`{"username":"admin","password":%q,"otp":%q}`, cfg.ConsolePassword, code), nil, "").Code
	}
	now := time.Now()
	code, err := totp.GenerateCode(cfg.ConsoleTOTP, now)
	if err != nil {
		t.Fatal(err)
	}
	if login("") != 401 || login(code) != 204 || login(" "+code) != 401 {
		t.Fatal("TOTP validation or replay prevention failed")
	}
	s := consoleSessions{active: map[string]time.Time{}}
	s.loginOTP(true, now, "111111")
	s.loginOTP(true, now, "222222")
	if _, status := s.loginOTP(true, now, "111111"); status != 401 {
		t.Fatal("accepted previous time window twice")
	}
}

func TestExistingEnvironmentKeepsTemplateVersion(t *testing.T) {
	db := testDatabase(t)
	ctx := t.Context()
	cfg := testConfig()
	cfg.ConsolePassword = identity.New("password")
	h := consoleHandler(cfg, db)
	token := tokenFor(t, h, cfg)
	login := browserRequest(h, "POST", "/console/login", fmt.Sprintf(`{"username":"admin","password":%q}`, cfg.ConsolePassword), nil, "")
	if login.Code != 204 {
		t.Fatal(login.Code)
	}
	cookie := login.Result().Cookies()[0]
	if err := db.RegisterNode(ctx, model.NodeRegistration{ID: cfg.AgentID, Name: "ci", Capacity: model.NodeCapacity{CPUMilli: 2000, MemoryMiB: 4096}}); err != nil {
		t.Fatal(err)
	}
	current, err := db.AdminTemplates(ctx, cfg.APITenantID, cfg.APIProjectID, "tpl_nginx")
	if err != nil || len(current) != 1 {
		t.Fatal("seed template", err)
	}
	tpl := current[0]
	originalImage := tpl.Image
	write := func(method, path, etag, body string, want int) string {
		t.Helper()
		w := request(h, method, path, token, identity.New("key"), etag, body)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Header().Get("Location")
	}
	finish := func(action string, revision int64, cpu int64, exposure string) {
		t.Helper()
		task, err := db.LeaseTask(ctx, cfg.AgentID, time.Now().Add(-cfg.NodeOfflineAfter))
		if err != nil || task == nil || task.Action != action || task.Revision != revision {
			t.Fatalf("lease %s: %+v %v", action, task, err)
		}
		spec := task.Spec
		if spec.TemplateVersion != 1 || spec.ResolvedImage != originalImage || spec.Resources.Limits.CPUMilli != cpu ||
			len(spec.Ports) != 1 || spec.Ports[0].ContainerPort != 8080 || spec.Ports[0].Exposure != exposure {
			t.Fatalf("unexpected %s spec: %+v", action, spec)
		}
		if err := db.ReportTask(ctx, cfg.AgentID, task.ID, task.LeaseToken, nil, &model.TaskResult{Success: true, Phase: "RUNNING"}); err != nil {
			t.Fatal(err)
		}
	}
	const create = projectPath + "/environments"
	path := write("POST", create, "", createPayload, 202)
	finish("CREATE", 1, 500, "PROJECT")
	const endpoint = "/console/api/v1/admin/templates/tpl_nginx"
	tpl.Image = "nginx:alpine"
	tpl.ResourcePolicy.MaxCPU = 500
	tpl.Ports[0].ContainerPort = 8081
	for _, status := range []string{"ACTIVE", "DISABLED"} {
		tpl.Status = status
		data, err := json.Marshal(tpl)
		if err != nil {
			t.Fatal(err)
		}
		w := browserRequest(h, "PUT", endpoint, string(data), cookie, "")
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &tpl) != nil {
			t.Fatalf("version update: %d %s", w.Code, w.Body)
		}
		other := strings.Replace(createPayload, "test-web", "new-web", 1)
		write("POST", create, "", strings.Replace(other, `"templateId"`, `"templateVersion":1,"templateId"`, 1), 400)
		if status == "DISABLED" {
			write("POST", create, "", other, 400)
		}
	}
	if w := browserRequest(h, "DELETE", endpoint, `{"version":3}`, cookie, ""); w.Code != 204 {
		t.Fatal(w.Code, w.Body)
	}
	write("POST", create, "", strings.Replace(createPayload, "test-web", "after-archive", 1), 400)
	write("PATCH", path, `"revision-1"`, `{"resources":{"requests":{"cpuMilli":1000},"limits":{"cpuMilli":1000}}}`, 202)
	finish("UPDATE", 2, 1000, "PROJECT")
	write("POST", path+"/actions/ports", `"revision-2"`, `{"ports":[{"name":"http","containerPort":8080,"protocol":"TCP","exposure":"NONE"}]}`, 202)
	finish("PORTS", 3, 1000, "NONE")
	write("POST", path+"/actions/reinstall", `"revision-3"`, `{}`, 202)
	finish("REINSTALL", 4, 1000, "NONE")
}

func TestAdminPoliciesAndTemplates(t *testing.T) {
	db := testDatabase(t)
	cfg := testConfig()
	cfg.ConsolePassword = identity.New("password")
	cfg.WecomKey = identity.New("fake")
	h := consoleHandler(cfg, db)
	adminToken := tokenFor(t, h, cfg)
	w := browserRequest(h, "POST", "/console/login", fmt.Sprintf(`{"username":"admin","password":%q}`, cfg.ConsolePassword), nil, "")
	cookie := w.Result().Cookies()[0]
	for _, p := range []string{"clients", "templates", "settings", "audit", "alerts", "diagnostics", "products", "customers", "nodes"} {
		if w := request(h, "GET", "/api/v1/admin/"+p, adminToken, "", "", ""); w.Code != 403 {
			t.Fatalf("OAuth admin %s: %d", p, w.Code)
		}
	}
	call := func(method, path string, body any, expected int, out any) string {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := browserRequest(h, method, "/console/api/v1/admin/"+path, string(b), cookie, "")
		if w.Code != expected {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
		return w.Body.String()
	}
	var client struct{ ID, Secret string }
	p := clientPolicy{Name: "ci", Enabled: true, RPM: 1, Scopes: []string{"environment:read"}, CIDRs: []string{"192.0.2.0/24"}}
	call("POST", "clients", p, 200, &client)
	if len(client.Secret) < 32 || strings.Contains(call("GET", "clients", nil, 200, nil), client.Secret) {
		t.Fatal("invalid one-time credential")
	}
	cfg.APIClientID, cfg.APIClientSecret = client.ID, client.Secret
	token := tokenFor(t, h, cfg)
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {client.ID}, "client_secret": {client.Secret}, "scope": {"environment:write"}}
	if request(h, "POST", "/oauth2/token", "", "", "", form.Encode()).Code != 400 {
		t.Fatal("ungranted scope")
	}
	for _, want := range []int{200, 429} {
		if res := request(h, "GET", projectPath+"/quota", token, "", "", ""); res.Code != want {
			t.Fatal("rate limit", res.Code, res.Body)
		}
	}
	path := "clients/" + client.ID
	p.CIDRs = []string{"127.0.0.1/32"}
	call("PUT", path, p, 204, nil)
	if request(h, "GET", projectPath+"/quota", token, "", "", "").Code != 403 {
		t.Fatal("CIDR change not enforced")
	}
	p.CIDRs = nil
	p.Enabled = false
	call("PUT", path, p, 204, nil)
	if request(h, "GET", projectPath+"/quota", token, "", "", "").Code != 403 {
		t.Fatal("disabled credential accepted")
	}
	p.Scopes = nil
	call("PUT", path, p, 400, nil)
	call("DELETE", path, nil, 204, nil)
	var templates struct{ Items []store.AdminTemplate }
	call("GET", "templates", nil, 200, &templates)
	if len(templates.Items) != 10 || templates.Items[0].ID != "tpl_nginx" {
		t.Fatal("seed templates", len(templates.Items))
	}
	tpl := templates.Items[0]
	tpl.RunAs = "0:0"
	call("POST", "templates", tpl, 400, nil)
	tpl.RunAs = "101:101"
	tpl.VolumePath = "/etc/data"
	call("POST", "templates", tpl, 400, nil)
	tpl.VolumePath = "/data"
	tpl.Name = "test"
	tpl.HealthCheck = nil
	tpl.Command = []string{"sleep", "3600"}
	var saved store.AdminTemplate
	call("POST", "templates", tpl, 200, &saved)
	path = "templates/" + saved.ID
	if saved.Version != 1 || saved.ID == tpl.ID {
		t.Fatal("copy template")
	}
	call("PUT", path, saved, 200, nil)
	call("PUT", path, saved, 412, nil)
	call("GET", path, nil, 200, &templates)
	if len(templates.Items) != 2 || templates.Items[1].Status != "DEPRECATED" || templates.Items[0].Command[0] != "sleep" {
		t.Fatal("template history")
	}
	call("DELETE", path, map[string]int{"version": 2}, 204, nil)
	if strings.Contains(call("GET", "templates", nil, 200, nil), saved.ID) {
		t.Fatal("archived template listed")
	}
	err := db.RegisterNode(t.Context(), model.NodeRegistration{ID: cfg.AgentID, Name: "ci", Capacity: model.NodeCapacity{CPUMilli: 2000, MemoryMiB: 4096}})
	if err != nil {
		t.Fatal(err)
	}
	settings := platformSettings{Name: "Testing", TTL: 3600, Quota: model.Quota{CPUMilli: 2000, MemoryMiB: 4096, Environments: 4}, Wecom: true}
	call("PUT", "settings", settings, 204, nil)
	if strings.Contains(call("GET", "settings", nil, 200, nil), cfg.WecomKey) {
		t.Fatal("alert key returned")
	}
	w = request(h, "POST", projectPath+"/environments", adminToken, "create", "", createPayload)
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Body)
	}
	var ttl int
	if err := db.Pool.QueryRow(t.Context(), `SELECT (spec->'lifecycle'->>'ttlSeconds')::integer FROM environment_specs`).Scan(&ttl); err != nil || ttl != 3600 {
		t.Fatal("default TTL", err, ttl)
	}
	settings.Quota.CPUMilli = 100
	call("PUT", "settings", settings, 409, nil)
	if _, err := db.Pool.Exec(t.Context(), `UPDATE nodes SET status='UNREACHABLE'`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(call("GET", "alerts", nil, 200, nil), "PENDING") {
		t.Fatal("missing notification")
	}
	if !strings.Contains(call("GET", "audit?q=POST_CLIENTS", nil, 200, nil), client.ID) {
		t.Fatal("audit record missing")
	}
	call("GET", "diagnostics", nil, 200, nil)
}
