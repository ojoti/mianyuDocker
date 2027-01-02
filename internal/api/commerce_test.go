package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

const sampleCustomer = `{"userId":"alex","name":"Alex","enabled":true,"quota":{"cpuMilli":1000,"environments":1}}`
const sampleProduct = `{"productId":"small","name":"Small","templateId":"tpl_nginx","cpu":0.5,"memoryMiB":512,"trafficGiB":1,"durationDays":60,"graceDays":3,"portCount":1,"enabled":true}`
const sampleOrder = `{"orderId":"invoice-1","userId":"alex","productId":"small","cpu":0.5,"memoryMiB":512,"nodeId":"local-node-1"}`

func TestCommercePortalAssets(t *testing.T) {
	h := consoleHandler(testConfig(), nil)
	for path, mime := range map[string]string{"": "text/html", "portal.js": "text/javascript", "portal.css": "text/css", "icons.svg": "image/svg+xml", "mark.png": "image/png"} {
		w := request(h, "GET", "/portal/"+path, "", "", "", "")
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), mime) || w.Header().Get("Referrer-Policy") != "no-referrer" ||
			!strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") || w.Body.Len() == 0 {
			t.Fatalf("invalid portal asset %s (%d)", path, w.Code)
		}
	}
	for _, path := range []string{"/portal/console.js", "/portal/admin.js", "/portal/index.html"} {
		if w := request(h, "GET", path, "", "", "", ""); w.Code != 404 {
			t.Fatalf("unexpected asset %s", path)
		}
	}
	if w := browserRequest(h, "GET", "/portal/orders", "", nil, ""); w.Code != 403 {
		t.Fatal("console header must not grant portal access")
	}
	r := httptest.NewRequest("POST", "/portal/login", strings.NewReader(`{"ticket":"sample"}`))
	r.Header.Set("Origin", "https://another.example.com")
	r.Header.Set("X-Mianyu-Portal", "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin ticket exchange accepted")
	}
}

func TestCommercePostgres(t *testing.T) {
	db := testDatabase(t)
	ctx := context.Background()
	cfg := testConfig()
	cfg.ConsolePassword = identity.New("password")
	cfg.PublicBaseURL = "https://example.com"
	h := consoleHandler(cfg, db)
	login := browserRequest(h, "POST", "/console/login", fmt.Sprintf(`{"username":"admin","password":%q}`, cfg.ConsolePassword), nil, "")
	if login.Code != 204 {
		t.Fatal(login.Code)
	}
	admin := login.Result().Cookies()[0]
	token := tokenFor(t, h, cfg)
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
	catalog := func(method, path, body string, status int) {
		t.Helper()
		check(browserRequest(h, method, "/console/api/v1/admin/"+path, body, admin, ""), status, nil)
	}
	call := func(method, path, key, body string, status int, out any) {
		t.Helper()
		check(request(h, method, projectPath+path, token, key, "", body), status, out)
	}
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	reconcile := func() {
		t.Helper()
		if err := db.ReconcileCommerce(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	finish := func(action, phase string) {
		t.Helper()
		task, err := db.LeaseTask(ctx, cfg.AgentID, time.Now().Add(-time.Minute))
		if err != nil || task == nil || task.Action != action {
			t.Fatalf("expected %s, task=%+v err=%v", action, task, err)
		}
		if action == "CREATE" && (task.Spec.Ports[0].Exposure != "PROJECT" || task.Spec.Resources.Limits.CPUMilli != 500) {
			t.Fatalf("wrong contract: %+v", task.Spec)
		}
		if err = db.ReportTask(ctx, cfg.AgentID, task.ID, task.LeaseToken, nil, &model.TaskResult{Success: true, Phase: phase}); err != nil {
			t.Fatal(err)
		}
	}
	check(request(h, "GET", "/api/v1/admin/customers", token, "", "", ""), 403, nil)
	catalog("POST", "customers", sampleCustomer, 201)
	catalog("POST", "customers", sampleCustomer, 409)
	catalog("POST", "customers", strings.ReplaceAll(sampleCustomer, "alex", "sam"), 201)
	catalog("GET", "customers/alex", "", 200)
	catalog("POST", "products", strings.Replace(sampleProduct, `"cpu":0.5`, `"cpu":3`, 1), 400)
	catalog("POST", "products", sampleProduct, 201)
	catalog("GET", "products/small", "", 200)
	var catalogItems struct {
		Items []store.ProductListing `json:"items"`
	}
	assertAvailable := func(available bool) {
		t.Helper()
		call("GET", "/products", "", "", 200, &catalogItems)
		if (len(catalogItems.Items) == 1) != available {
			t.Fatalf("unexpected list: %+v", catalogItems.Items)
		}
		var listing store.ProductListing
		check(browserRequest(h, "GET", "/console/api/v1/admin/products/small", "", admin, ""), 200, &listing)
		if !listing.Enabled || listing.Available != available {
			t.Fatalf("availability mismatch: %+v", listing)
		}
	}
	assertAvailable(true)
	run(`UPDATE environment_templates SET status='DISABLED' WHERE id='tpl_nginx' AND status='ACTIVE'`)
	assertAvailable(false)
	call("POST", "/orders", "disabled-template", sampleOrder, 409, nil)
	run(`UPDATE environment_templates SET status='ACTIVE',ports=jsonb_set(ports,'{0,exposure}','"NONE"') WHERE id='tpl_nginx' AND status='DISABLED'`)
	assertAvailable(false)
	call("POST", "/orders", "port-mismatch", sampleOrder, 409, nil)
	run(`UPDATE environment_templates SET ports=jsonb_set(ports,'{0,exposure}','"PUBLIC"') WHERE id='tpl_nginx' AND status='ACTIVE'`)
	assertAvailable(true)
	call("POST", "/orders", "", sampleOrder, 400, nil)
	call("POST", "/orders", "invalid", strings.Replace(sampleOrder, "0.5", "1.5", 1), 400, nil)
	call("POST", "/orders", "failed", sampleOrder, 503, nil)
	call("GET", "/orders/invoice-1", "", "", 404, nil)
	if err := db.RegisterNode(ctx, model.NodeRegistration{ID: cfg.AgentID, Name: "local", Capacity: model.NodeCapacity{CPUMilli: 2000, MemoryMiB: 2048}}); err != nil {
		t.Fatal(err)
	}
	results := make([]*httptest.ResponseRecorder, 8)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = request(h, "POST", projectPath+"/orders", token, "k", "", sampleOrder)
		}()
	}
	wg.Wait()
	var accepted store.Accepted
	for i, w := range results {
		check(w, 202, &accepted)
		if w.Body.String() != results[0].Body.String() {
			t.Fatalf("different result at %d", i)
		}
	}
	call("POST", "/orders", "extra", sampleOrder, 409, nil)
	call("POST", "/orders", "quota", strings.Replace(sampleOrder, "invoice-1", "invoice-2", 1), 409, nil)
	finish("CREATE", "RUNNING")
	catalog("DELETE", "customers/alex", "", 409)
	catalog("DELETE", "products/small", "", 204)
	call("POST", "/orders", "k", sampleOrder, 202, nil)
	var o model.Order
	call("GET", "/orders/invoice-1", "", "", 200, &o)
	if o.Product.DurationDays != 60 || o.ExpiresAt.Sub(o.CreatedAt) != 60*24*time.Hour || o.EnvironmentID != accepted.EnvironmentID {
		t.Fatal(o)
	}
	path := "/api/v1/environments/" + o.EnvironmentID
	check(request(h, "PATCH", path, token, "resize", `"revision-1"`, `{"lifecycle":{"ttlSeconds":86400}}`), 409, nil)
	renew := "/orders/invoice-1/renew"
	var result struct {
		ExpiresAt time.Time `json:"expiresAt"`
	}
	for range 2 {
		call("POST", renew, "renew-1", `{"days":1}`, 200, &result)
		if !result.ExpiresAt.Equal(o.ExpiresAt.Add(24 * time.Hour)) {
			t.Fatal("incorrect renewal date")
		}
	}
	call("POST", renew, "renew-1", `{"days":2}`, 409, nil)

	portal := func(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/portal/"+path, strings.NewReader(body))
		r.Header.Set("X-Mianyu-Portal", "1")
		r.Header.Set("Origin", cfg.PublicBaseURL)
		r.Header.Set("Idempotency-Key", identity.New("portal"))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	getSession := func(userID string) *http.Cookie {
		t.Helper()
		var ticket struct {
			URL string `json:"url"`
		}
		call("POST", "/sso", "", fmt.Sprintf(`{"userId":%q}`, userID), 200, &ticket)
		u, err := url.Parse(ticket.URL)
		if err != nil || u.Path != "/portal/" || u.RawQuery != "" || !strings.HasPrefix(u.Fragment, "ticket=") {
			t.Fatal("invalid SSO link")
		}
		body := fmt.Sprintf(`{"ticket":%q}`, strings.TrimPrefix(u.Fragment, "ticket="))
		w := portal("POST", "login", body, nil)
		check(w, 204, nil)
		check(portal("POST", "login", body, nil), 401, nil)
		cookie := w.Result().Cookies()[0]
		if cookie.Path != "/portal/" || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
			t.Fatal("cookie policy")
		}
		return cookie
	}
	alex, sam := getSession("alex"), getSession("sam")
	check(portal("GET", "brand", "", nil), 401, nil)
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO project_brand(project_id,accent,logo) VALUES ('prj_demo','rose','')`); err != nil {
		t.Fatal(err)
	}
	var customerBrand branding
	check(portal("GET", "brand?projectId=other", "", alex), 200, &customerBrand)
	if customerBrand.Accent != "rose" {
		t.Fatal("wrong portal brand")
	}
	read := portal("GET", "orders?userId=sam", "", alex)
	check(read, 200, nil)
	if !strings.Contains(read.Body.String(), o.EnvironmentID) || strings.Contains(read.Body.String(), `"nodeId"`) || strings.Contains(read.Body.String(), `"spec"`) {
		t.Fatal(read.Body)
	}
	other := portal("GET", "orders?userId=alex", "", sam)
	check(other, 200, nil)
	if strings.Contains(other.Body.String(), o.EnvironmentID) {
		t.Fatal("cross-customer read")
	}
	action := "environments/" + o.EnvironmentID + "/actions/"
	for _, path := range []string{"metrics", "backups"} {
		check(portal("GET", "environments/"+o.EnvironmentID+"/"+path, "", sam), 403, nil)
		check(portal("GET", "environments/"+o.EnvironmentID+"/"+path, "", alex), 200, nil)
	}
	check(portal("POST", action+"reinstall", "", sam), 403, nil)
	check(portal("POST", action+"reinstall", "", alex), 428, nil)
	check(portal("POST", action+"restore", `{"sourceEnvironmentId":"foreign","backupId":"unknown"}`, alex), 400, nil)
	check(portal("POST", action+"backup", "", sam), 403, nil)
	check(portal("POST", action+"backup", "", alex), 409, nil)
	check(portal("POST", action+"stop", "", sam), 403, nil)
	check(portal("POST", action+"delete", "", alex), 403, nil)
	check(browserRequest(h, "GET", "/console/api/v1/admin/customers", "", alex, ""), 401, nil)
	check(portal("POST", "logout", "", sam), 204, nil)
	check(portal("GET", "orders", "", sam), 401, nil)

	run(`INSERT INTO environment_traffic(environment_id,month,rx_bytes,tx_bytes)
		VALUES($1,date_trunc('month',now())::date,536870912,536870912)`, o.EnvironmentID)
	reconcile()
	finish("STOP", "STOPPED")
	check(portal("POST", action+"start", "", alex), 409, nil)
	check(request(h, "POST", path+"/actions/start", token, "manual", "", ""), 409, nil)
	run(`UPDATE environment_traffic SET month=(month-interval '1 month')::date`)
	reconcile()
	finish("START", "RUNNING")
	check(portal("POST", action+"stop", "", alex), 202, nil)
	finish("STOP", "STOPPED")
	catalog("PUT", "customers/alex", strings.Replace(sampleCustomer, "true", "false", 1), 200)
	check(portal("GET", "orders", "", alex), 401, nil)
	reconcile()
	catalog("PUT", "customers/alex", sampleCustomer, 200)
	check(portal("GET", "orders", "", alex), 401, nil)
	reconcile()
	if task, err := db.LeaseTask(ctx, cfg.AgentID, time.Now().Add(-time.Minute)); err != nil || task != nil {
		t.Fatal("manual stop was lost")
	}
	check(request(h, "POST", path+"/actions/start", token, "manual-2", "", ""), 202, nil)
	finish("START", "RUNNING")
	check(request(h, "POST", path+"/actions/restart", token, "before-expiry", "", ""), 202, nil)
	run(`UPDATE environments SET created_at=now()-interval '60 days',expires_at=now()-interval '1 day' WHERE id=$1`, o.EnvironmentID)
	reconcile()
	finish("STOP", "STOPPED")
	call("POST", renew, "renew-2", `{"days":30}`, 200, &result)
	if time.Until(result.ExpiresAt) < 29*24*time.Hour {
		t.Fatal("renewal charged for already expired days")
	}
	reconcile()
	finish("START", "RUNNING")
	// A busier, older order must not keep the rest of the batch from being reclaimed.
	catalog("POST", "products", strings.Replace(sampleProduct, "small", "small-2", 1), 201)
	var second store.Accepted
	call("POST", "/orders", "second", `{"orderId":"invoice-2","userId":"sam","productId":"small-2"}`, 202, &second)
	finish("CREATE", "RUNNING")
	run(`INSERT INTO tool_jobs(id,tenant_id,project_id,actor,node_id,environment_id,revision,kind,idempotency_key,request_hash,status)
		SELECT 'busy',tenant_id,project_id,'test',node_id,id,revision,'BACKUP','job-key',''::bytea,'RUNNING' FROM environments WHERE id=$1`, o.EnvironmentID)
	run(`UPDATE environments SET expires_at=now()-interval '5 days' WHERE id=$1`, o.EnvironmentID)
	run(`UPDATE environments SET created_at=now()-interval '60 days',expires_at=now()-interval '4 days' WHERE id=$1`, second.EnvironmentID)
	call("POST", renew, "renew-3", `{"days":30}`, 409, nil)
	reconcile()
	var pending model.Order
	call("GET", "/orders/invoice-1", "", "", 200, &pending)
	if pending.Phase != "RUNNING" {
		t.Fatalf("tool job must retain the lease: %+v", pending)
	}
	call("GET", "/orders/invoice-2", "", "", 200, &pending)
	if pending.Phase != "DELETING" {
		t.Fatalf("unrelated order blocked: %+v", pending)
	}
	finish("DELETE", "DELETED")
	run(`UPDATE tool_jobs SET deadline=now()-interval '1 second' WHERE id='busy'`)
	reconcile()
	finish("DELETE", "DELETED")
	catalog("DELETE", "customers/alex", "", 204)
}
