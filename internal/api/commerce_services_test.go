package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

func TestCommerceServices(t *testing.T) {
	db := testDatabase(t)
	ctx := t.Context()
	cfg := testConfig()
	cfg.ConsolePassword = identity.New("password")
	h := consoleHandler(cfg, db)
	mainToken := tokenFor(t, h, cfg)
	admin := browserRequest(h, "POST", "/console/login", fmt.Sprintf(`{"username":"admin","password":%q}`, cfg.ConsolePassword), nil, "")
	if admin.Code != 204 {
		t.Fatal(admin.Code)
	}
	cookie := admin.Result().Cookies()[0]
	check := func(w *httptest.ResponseRecorder, status int, out any) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("expected %d, got %d %s", status, w.Code, w.Body)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
	}
	manage := func(method, path, body string, status int, out any) *httptest.ResponseRecorder {
		t.Helper()
		w := browserRequest(h, method, "/console/api/v1/admin/"+path, body, cookie, "")
		check(w, status, out)
		return w
	}
	if err := db.RegisterNode(ctx, model.NodeRegistration{ID: cfg.AgentID, Name: "local", Capacity: model.NodeCapacity{CPUMilli: 4000, MemoryMiB: 4096}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE environment_templates SET security_policy=security_policy||'{"volumePath":"/workspace"}'::jsonb WHERE id='tpl_nginx'`); err != nil {
		t.Fatal(err)
	}
	finish := func(action, phase string) {
		t.Helper()
		task, err := db.LeaseTask(ctx, cfg.AgentID, time.Now().Add(-time.Minute))
		if err != nil || task == nil || task.Action != action {
			t.Fatalf("expected %s, got %+v %v", action, task, err)
		}
		if err = db.ReportTask(ctx, cfg.AgentID, task.ID, task.LeaseToken, nil, &model.TaskResult{Success: true, Phase: phase}); err != nil {
			t.Fatal(err)
		}
	}
	manage("POST", "customers", sampleCustomer, 201, nil)
	manage("POST", "products", sampleProduct, 201, nil)
	large := strings.NewReplacer(`"small"`, `"large"`, `"cpu":0.5`, `"cpu":1`).Replace(sampleProduct)
	manage("POST", "products", large, 201, nil)
	manage("POST", "products", strings.NewReplacer(`"large"`, `"huge"`, `"cpu":1`, `"cpu":1.5`).Replace(large), 201, nil)
	var created store.Accepted
	check(request(h, "POST", projectPath+"/orders", mainToken, "initial", "", sampleOrder), 202, &created)
	finish("CREATE", "RUNNING")
	const invoice = projectPath + "/orders/invoice-1"
	read := func() model.Order {
		t.Helper()
		var order model.Order
		check(request(h, "GET", invoice, mainToken, "", "", ""), 200, &order)
		return order
	}
	adjust := func(key, body string, status int) {
		t.Helper()
		check(request(h, "POST", invoice+"/adjust", mainToken, key, "", body), status, nil)
	}
	reconcile := func() {
		t.Helper()
		if err := db.ReconcileCommerce(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	orig := read()
	check(request(h, "POST", projectPath+"/orders/batch-renew", mainToken, "bad", "", `{"days":5,"orderIds":["invoice-1","unknown"]}`), 404, nil)
	if !read().ExpiresAt.Equal(orig.ExpiresAt) {
		t.Fatal("partial batch renewal")
	}
	for range 2 {
		check(request(h, "POST", projectPath+"/orders/batch-renew", mainToken, "batch", "", `{"days":5,"orderIds":["invoice-1"]}`), 200, nil)
	}
	paidUntil := orig.ExpiresAt.Add(5 * 24 * time.Hour)
	if !read().ExpiresAt.Equal(paidUntil) {
		t.Fatal("duplicate batch renewal")
	}
	adjust("bad", `{"action":"add-traffic","gib":-1}`, 400)
	cmd := store.Command{Tenant: cfg.APITenantID, Project: cfg.APIProjectID, Actor: cfg.APIClientID}
	ticket, _, err := db.IssueTicket(ctx, cmd, "alex")
	if err != nil {
		t.Fatal(err)
	}
	session, err := db.ExchangeTicket(ctx, cmd, ticket, "")
	if err != nil {
		t.Fatal(err)
	}
	portal := func(method, path, key, body string, status int, out any) {
		t.Helper()
		r := httptest.NewRequest(method, "/portal/environments/"+created.EnvironmentID+"/"+path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: portalCookie, Value: session})
		r.Header.Set("X-Mianyu-Portal", "1")
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		check(w, status, out)
	}
	tasks := "/internal/v1/agents/" + cfg.AgentID + "/tasks/"
	lease := func(status int) model.AgentTask {
		t.Helper()
		var task model.AgentTask
		var out any
		if status == 200 {
			out = &task
		}
		check(request(h, "POST", tasks+"lease?lane=tools-first", cfg.AgentToken, "", "", ""), status, out)
		return task
	}
	var job struct{ ID string }
	var state struct{ Status string }
	portal("POST", "actions/backup", "stale", "", 202, &job)
	adjust("stop", `{"action":"freeze"}`, 200)
	lease(204)
	portal("GET", "jobs/"+job.ID, "", "", 200, &state)
	if state.Status != "FAILED" {
		t.Fatal("queued backup was not revoked", state)
	}
	portal("POST", "actions/backup", "frozen", "", 409, nil)
	var list struct{ Items []model.Order }
	check(request(h, "GET", projectPath+"/orders?state=FROZEN&q=INVOICE&sort=latest", mainToken, "", "", ""), 200, &list)
	if len(list.Items) != 1 || !list.Items[0].Frozen || list.Items[0].Suspension != "FROZEN" {
		t.Fatal("incorrect filter", list)
	}
	reconcile()
	finish("STOP", "STOPPED")
	adjust("resume", `{"action":"unfreeze"}`, 200)
	reconcile()
	finish("START", "RUNNING")
	completeTool := func(kind string, result *model.ToolResult) {
		t.Helper()
		task := lease(200)
		if task.ID != job.ID || task.Tool == nil || task.Tool.Kind != kind || task.Tool.ArchiveEnvironment() != created.EnvironmentID {
			t.Fatal("invalid portal tool lease", task)
		}
		if kind == "BACKUP" {
			result.BackupID = task.Tool.BackupID
		} else if task.Tool.BackupID != result.BackupID || task.Tool.Digest != result.Digest {
			t.Fatal("incorrect restore source")
		}
		body, _ := json.Marshal(model.TaskResult{Success: true, LeaseToken: task.LeaseToken, Tool: result})
		check(request(h, "POST", tasks+task.ID+"/result", cfg.AgentToken, "", "", string(body)), 204, nil)
		portal("GET", "jobs/"+job.ID, "", "", 200, &state)
		if state.Status != "SUCCEEDED" {
			t.Fatal("portal tool result missing", state)
		}
	}
	for range 2 {
		portal("POST", "actions/backup", "save", "", 202, &job)
	}
	archive := &model.ToolResult{Size: 2048, Digest: strings.Repeat("a", 64)}
	completeTool("BACKUP", archive)
	var backups struct{ Items []struct{ ID string } }
	portal("GET", "backups", "", "", 200, &backups)
	if !orig.HasVolume || len(backups.Items) != 1 || backups.Items[0].ID != archive.BackupID {
		t.Fatal("missing portal backup", backups)
	}
	restore := fmt.Sprintf(`{"backupId":%q}`, archive.BackupID)
	portal("POST", "actions/restore", "busy", restore, 409, nil)
	portal("POST", "actions/stop", "pause", "", 202, nil)
	finish("STOP", "STOPPED")
	portal("POST", "actions/restore", "restore", restore, 202, &job)
	completeTool("RESTORE", archive)
	portal("POST", "actions/start", "start", "", 202, nil)
	finish("START", "RUNNING")
	adjust("excess", `{"action":"change-plan","productId":"huge"}`, 409)
	for range 2 {
		adjust("upgrade", `{"action":"change-plan","productId":"large"}`, 202)
	}
	if pending := read(); pending.Product.ProductID != "small" || pending.PendingProduct == nil || pending.PendingProduct.ProductID != "large" {
		t.Fatal("unconfirmed contract", pending)
	}
	finish("UPDATE", "RUNNING")
	if after := read(); after.Product.ProductID != "large" || after.PendingProduct != nil || !after.ExpiresAt.Equal(paidUntil) {
		t.Fatal("upgrade", after)
	}
	adjust("downgrade", `{"action":"change-plan","productId":"small"}`, 202)
	finish("UPDATE", "RUNNING")
	if after := read(); after.Product.ProductID != "small" || !after.ExpiresAt.Equal(paidUntil) {
		t.Fatal("downgrade", after)
	}
	targets, err := db.FleetTargets(ctx, cfg.AgentID, time.Now().Add(-time.Minute))
	if err != nil || len(targets) != 1 {
		t.Fatal(targets, err)
	}
	sample := model.FleetSample{FleetTarget: targets[0], ContainerID: "ctr", State: "RUNNING", RXBytes: 1 << 30, TXBytes: 4096, CPUPercent: 20, MemoryBytes: 1024}
	for range 2 {
		if err = db.RecordFleet(ctx, cfg.AgentID, []model.FleetSample{sample}, false); err != nil {
			t.Fatal(err)
		}
	}
	if read().Suspension != "TRAFFIC" {
		t.Fatal("monthly traffic policy")
	}
	for range 2 {
		adjust("pack", `{"action":"add-traffic","gib":1}`, 200)
	}
	adjust("pack", `{"action":"add-traffic","gib":2}`, 409)
	if after := read(); after.Suspension != "" || after.TrafficLimitGiB != 2 || after.ExtraGiB != 1 {
		t.Fatal("traffic pack", after)
	}
	adjust("reset", `{"action":"reset-traffic"}`, 200)
	if after := read(); after.RXBytes != 0 || after.TXBytes != 0 || after.TrafficLimitGiB != 2 {
		t.Fatal("billing reset", after)
	}
	var usage struct{ Items []store.HourlyUsage }
	usagePath := "/api/v1/environments/" + created.EnvironmentID + "/usage"
	check(request(h, "GET", usagePath, mainToken, "", "", ""), 200, &usage)
	if len(usage.Items) != 1 || usage.Items[0].Samples != 1 || usage.Items[0].RX != sample.RXBytes || usage.Items[0].Disk != nil || usage.Items[0].Memory != 1024 {
		t.Fatal("hourly rollup", usage)
	}
	if _, err = db.Pool.Exec(ctx, `UPDATE environments SET expires_at=now()+interval '2 days' WHERE id=$1`, created.EnvironmentID); err != nil {
		t.Fatal(err)
	}
	reconcile()
	reconcile()
	var count int
	if err = db.Pool.QueryRow(ctx, `SELECT count(*) FROM fleet_alerts WHERE environment_id=$1 AND code='ORDER_EXPIRING'`, created.EnvironmentID).Scan(&count); err != nil || count != 1 {
		t.Fatal("expiry notification", count, err)
	}

	const partnerPath = "/api/v1/projects/west"
	const body = `{"name":"West","projectId":"west","enabled":true,"quota":{"environments":1,"cpuMilli":1000,"memoryMiB":1024}}`
	var partner partnerListing
	manage("POST", "partners", strings.Replace(body, `"name"`, `"copyCatalog":true,"name"`, 1), 200, &partner)
	if partner.ProjectID != "west" || partner.TenantID == cfg.APITenantID || partner.Secret == "" {
		t.Fatal("partner onboarding")
	}
	if strings.Contains(manage("GET", "partners", "", 200, nil).Body.String(), partner.Secret) {
		t.Fatal("secret leaked")
	}
	credentials := cfg
	credentials.APIClientID, credentials.APIClientSecret = partner.ClientID, partner.Secret
	token := tokenFor(t, h, credentials)
	check(request(h, "GET", projectPath+"/orders", token, "", "", ""), 403, nil)
	check(request(h, "GET", usagePath, token, "", "", ""), 404, nil)
	check(request(h, "GET", partnerPath+"/customers", mainToken, "", "", ""), 403, nil)
	check(request(h, "GET", projectPath+"/customers", mainToken, "", "", ""), 403, nil)
	check(request(h, "GET", partnerPath+"/orders/invoice-1", token, "", "", ""), 404, nil)
	check(request(h, "POST", partnerPath+"/customers", token, "", "", sampleCustomer), 201, nil)
	check(request(h, "POST", partnerPath+"/orders", token, "initial", "", sampleOrder), 202, nil)
	finish("CREATE", "RUNNING")
	manage("PUT", "partners/west", strings.Replace(body, `"cpuMilli":1000`, `"cpuMilli":100`, 1), 409, nil)
	manage("POST", "partners/west/rotate", "", 200, &partner)
	check(request(h, "GET", partnerPath+"/quota", token, "", "", ""), 403, nil)
	credentials.APIClientID, credentials.APIClientSecret = partner.ClientID, partner.Secret
	token = tokenFor(t, h, credentials)
	check(request(h, "GET", partnerPath+"/orders/invoice-1", token, "", "", ""), 200, nil)
	manage("PUT", "partners/west", strings.Replace(body, "true", "false", 1), 200, nil)
	check(request(h, "GET", partnerPath+"/orders", token, "", "", ""), 403, nil)
}
