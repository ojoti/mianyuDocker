package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/auth"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

type workspaceFixture struct {
	t      *testing.T
	s      *Server
	h      http.Handler
	cookie *http.Cookie
}

func workspaceSetup(t *testing.T) *workspaceFixture {
	t.Helper()
	cfg := testConfig()
	cfg.ConsolePassword = identity.New("pw")
	cfg.AllowPublicPorts = true
	s := NewServer(cfg, testDatabase(t), auth.NewTokenService(cfg.JWTSecret), slog.Default())
	f := &workspaceFixture{t: t, s: s, h: s.routes()}
	f.cookie = f.login()
	f.register(cfg.AgentID)
	return f
}

func (f *workspaceFixture) register(node string) {
	f.t.Helper()
	if err := f.s.store.RegisterNode(f.t.Context(), model.NodeRegistration{ID: node, Name: node,
		Capacity: model.NodeCapacity{CPUMilli: 8000, MemoryMiB: 8192}, Capabilities: model.NodeCapabilities{RestoreOnCreate: true}}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *workspaceFixture) login() *http.Cookie {
	f.t.Helper()
	w := browserRequest(f.h, "POST", "/console/login", fmt.Sprintf(`{"username":"admin","password":%q}`, f.s.cfg.ConsolePassword), nil, "")
	if w.Code != 204 {
		f.t.Fatal(w.Code, w.Body)
	}
	return w.Result().Cookies()[0]
}

func (f *workspaceFixture) call(method, path, body string, code int, dst any) {
	f.t.Helper()
	f.callRevision(method, path, body, 1, code, dst)
}

func (f *workspaceFixture) callRevision(method, path, body string, revision, code int, dst any) {
	f.t.Helper()
	r := httptest.NewRequest(method, "/console/api/v1/"+path, strings.NewReader(body))
	r.AddCookie(f.cookie)
	r.Header.Set("X-Mianyu-Console", "1")
	r.Header.Set("Idempotency-Key", identity.New("key"))
	r.Header.Set("If-Match", fmt.Sprintf(`"revision-%d"`, revision))
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != code {
		f.t.Fatalf("%s %s: want %d; got %d: %s", method, path, code, w.Code, w.Body)
	}
	if dst != nil {
		if err := json.Unmarshal(w.Body.Bytes(), dst); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *workspaceFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.s.store.Pool.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *workspaceFixture) create(name string) string {
	f.t.Helper()
	var created store.Accepted
	f.call("POST", "projects/prj_demo/environments", strings.Replace(createPayload, "test-web", name, 1), 202, &created)
	return created.EnvironmentID
}

func (f *workspaceFixture) lease(node, action string) *model.AgentTask {
	f.t.Helper()
	task, err := f.s.store.LeaseTask(f.t.Context(), node, time.Now().Add(-time.Minute))
	if err != nil || task == nil || task.Action != action {
		f.t.Fatalf("%s: %+v %v", action, task, err)
	}
	return task
}

func (f *workspaceFixture) finish(task *model.AgentTask, phase string, ports ...model.Endpoint) {
	f.t.Helper()
	r := model.TaskResult{Phase: phase, Endpoints: ports, Success: phase != "FAILED", Cleaned: phase == "FAILED"}
	if err := f.s.store.ReportTask(f.t.Context(), task.NodeID, task.ID, task.LeaseToken, nil, &r); err != nil {
		f.t.Fatal(err)
	}
}

func (f *workspaceFixture) tool(kind string) *model.AgentTask {
	f.t.Helper()
	task, err := f.s.leaseTool(f.t.Context(), f.s.cfg.AgentID)
	if err != nil || task == nil || task.Tool.Kind != kind {
		f.t.Fatalf("%s: %+v %v", kind, task, err)
	}
	return task
}

func (f *workspaceFixture) archiveResult(task *model.AgentTask) {
	f.t.Helper()
	f.finishArchive(task, false)
}

func (f *workspaceFixture) finishArchive(task *model.AgentTask, cold bool) {
	f.t.Helper()
	result := model.TaskResult{Success: true, LeaseToken: task.LeaseToken, Tool: &model.ToolResult{
		BackupID: task.Tool.BackupID, Size: 2048, Digest: strings.Repeat("a", 64), Cold: cold}}
	if err := f.s.reportTool(f.t.Context(), task.NodeID, task.ID, result); err != nil {
		f.t.Fatal(err)
	}
}

func (f *workspaceFixture) backup(env string, remote, cold bool) string {
	f.t.Helper()
	f.call("POST", "admin/tools", fmt.Sprintf(`{"kind":"BACKUP","environmentId":%q,"remote":%t}`, env, remote), 202, nil)
	task := f.tool("BACKUP")
	f.finishArchive(task, cold)
	return task.Tool.BackupID
}

func TestWorkspaceSharedConsole(t *testing.T) {
	f := workspaceSetup(t)
	replica := consoleHandler(f.s.cfg, f.s.store)
	first := f.h
	f.h = replica
	f.call("GET", "overview", "", 200, nil)
	f.call("PUT", "admin/brand", `{"accent":"teal","logo":"YWJj"}`, 400, nil)
	f.call("PUT", "admin/brand", `{"accent":"untrusted"}`, 400, nil)
	f.call("PUT", "admin/brand", `{"accent":"teal"}`, 204, nil)
	f.h = first
	var brand branding
	f.call("GET", "admin/brand", "", 200, &brand)
	if brand.Accent != "teal" {
		t.Fatal(brand.Accent)
	}
	if w := request(first, "GET", "/api/v1/admin/brand", tokenFor(t, first, f.s.cfg), "", "", ""); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := browserRequest(replica, "POST", "/console/logout", "", f.cookie, ""); w.Code != 204 {
		t.Fatal(w.Code)
	}
	f.call("GET", "overview", "", 401, nil)
	for _, want := range []int{204, 401} {
		if _, got, err := f.s.sharedLogin(t.Context(), true, "345678", ""); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
}

func TestWorkspacePagination(t *testing.T) {
	f := workspaceSetup(t)
	for _, name := range []string{"api-one", "api-two", "api-three", "web"} {
		f.create(name)
	}
	f.exec(`UPDATE environments SET created_at=now(),expires_at=now()+interval '2 hours'`)
	for _, order := range []string{"latest", "oldest", "expiry"} {
		seen := map[string]bool{}
		var page struct {
			Items      []store.EnvironmentRecord
			NextCursor string
		}
		var last string
		for i := 0; i < 3; i++ {
			f.call("GET", "projects/prj_demo/environments?limit=1&q=API-&sort="+order+"&cursor="+url.QueryEscape(page.NextCursor), "", 200, &page)
			if len(page.Items) != 1 || seen[page.Items[0].ID] || (page.NextCursor == "") != (i == 2) {
				t.Fatal(order, page)
			}
			env := page.Items[0]
			if !strings.HasPrefix(env.Name, "api-") || last != "" && (last > env.ID) != (order == "latest") {
				t.Fatal(order, env.Name, env.ID, last)
			}
			last = env.ID
			seen[env.ID] = true
		}
	}
	for _, q := range []string{"sort=no", "cursor=bad", "q=" + strings.Repeat("x", 129)} {
		f.call("GET", "projects/prj_demo/environments?"+q, "", 400, nil)
	}
}

func TestWorkspaceTerminal(t *testing.T) {
	f := workspaceSetup(t)
	node := f.s.cfg.AgentID
	env := f.create("term")
	f.finish(f.lease(node, "CREATE"), "RUNNING")
	f.call("POST", "admin/tools", fmt.Sprintf(`{"kind":"PTY","environmentId":%q}`, env), 202, nil)
	task := f.tool("PTY")
	path := "admin/terminal/" + task.ID
	old := f.cookie
	f.cookie = f.login()
	f.call("POST", path, "{}", 404, nil)
	f.cookie = old
	f.call("POST", path, `{"cols":500,"rows":3}`, 400, nil)
	in, _ := json.Marshal(model.TerminalFrame{Cols: 80, Rows: 24, Data: []byte("read-private")})
	f.call("POST", path, string(in), 200, nil)
	var sealed []byte
	if err := f.s.store.Pool.QueryRow(t.Context(), `SELECT frame FROM terminal_frames WHERE job_id=$1`, task.ID).Scan(&sealed); err != nil || bytes.Contains(sealed, []byte("cmVhZC1wcml2YXRl")) {
		t.Fatal("unsealed frame", err)
	}
	agent := func(lease string, want int) model.TerminalFrame {
		t.Helper()
		body, _ := json.Marshal(model.TerminalExchange{Lease: lease, TerminalFrame: model.TerminalFrame{Data: []byte("reply")}})
		w := request(f.h, "POST", "/internal/v1/agents/"+node+"/terminal/"+task.ID, f.s.cfg.AgentToken, "", "", string(body))
		var frame model.TerminalFrame
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &frame) != nil {
			t.Fatal(w.Code, w.Body)
		}
		return frame
	}
	agent("wrong", 404)
	if v := agent(task.LeaseToken, 200); v.Cols != 80 || v.Rows != 24 || string(v.Data) != "read-private" {
		t.Fatal(v)
	}
	var out model.TerminalFrame
	f.call("POST", path, "{}", 200, &out)
	if string(out.Data) != "reply" {
		t.Fatal(out)
	}
	browserRequest(f.h, "POST", "/console/logout", "", f.cookie, "")
	if !agent(task.LeaseToken, 200).Close {
		t.Fatal("terminal remained open after logout")
	}
}

func TestWorkspaceBackupPolicy(t *testing.T) {
	f := workspaceSetup(t)
	f.exec(`UPDATE environment_templates SET security_policy=security_policy||'{"volumePath":"/data"}' WHERE id='tpl_nginx'`)
	env := f.create("scheduled")
	f.finish(f.lease(f.s.cfg.AgentID, "CREATE"), "RUNNING")
	schedule := "admin/environments/" + env + "/backup-schedule"
	f.call("PUT", schedule, `{"everyHours":24,"keepLast":100}`, 400, nil)
	f.call("PUT", schedule, `{"everyHours":24,"keepLast":1}`, 204, nil)
	f.call("POST", "admin/tools", fmt.Sprintf(`{"kind":"BACKUP","environmentId":%q}`, env), 202, nil)
	manual := f.tool("BACKUP")
	f.archiveResult(manual)
	var oldest string
	for i := 0; i < 2; i++ {
		f.exec(`UPDATE tool_schedules SET next_run=now()-interval '1 minute'`)
		task := f.tool("BACKUP")
		if i == 0 {
			oldest = task.Tool.BackupID
		}
		f.archiveResult(task)
	}
	prune := f.tool("DROP_BACKUP")
	if prune.Tool.BackupID != oldest {
		t.Fatal("retention chose incorrect archive")
	}
	f.archiveResult(prune)
	f.call("POST", "admin/tools", fmt.Sprintf(`{"kind":"VERIFY_BACKUP","environmentId":%q,"backupId":%q}`, env, manual.Tool.BackupID), 202, nil)
	verify := f.tool("VERIFY_BACKUP")
	f.archiveResult(verify)
	var backups struct{ Items []backupEntry }
	f.call("GET", "admin/backups", "", 200, &backups)
	if len(backups.Items) != 2 || backups.Items[1].VerifiedAt == nil || backups.Items[1].Scheduled {
		t.Fatal(backups.Items)
	}
	var jobs struct {
		Items []struct{ Kind, Status string }
	}
	f.call("GET", "admin/backup-jobs", "", 200, &jobs)
	if len(jobs.Items) != 5 || jobs.Items[0].Kind != "VERIFY_BACKUP" || jobs.Items[0].Status != "SUCCEEDED" {
		t.Fatal(jobs)
	}
}

func TestWorkspaceRoutes(t *testing.T) {
	f := workspaceSetup(t)
	node := f.s.cfg.AgentID
	env := f.create("public")
	f.finish(f.lease(node, "CREATE"), "RUNNING")
	input := fmt.Sprintf(`{"hostname":"web.apps.example.org","environmentId":%q,"port":"http"}`, env)
	f.call("POST", "admin/routes", input, 422, nil)
	f.s.ingress = ingressConfig{zone: "apps.example.org", nodes: map[string]netip.Addr{node: netip.MustParseAddr("192.0.2.22")}}
	for _, host := range []string{"apps.example.org", "notapps.example.org", "*.apps.example.org", "web.apps.example.org.test", "127.0.0.1"} {
		if f.s.ingress.permits(host) {
			t.Fatal(host)
		}
	}
	f.call("POST", "admin/routes", input, 404, nil)
	f.exec(`UPDATE environment_specs SET spec=jsonb_set(spec,'{ports,0,exposure}','"PUBLIC"')`)
	f.exec(`UPDATE environments SET endpoints='[{"name":"http","host":"wrong.example","hostPort":30808,"protocol":"TCP","exposure":"PUBLIC"}]'`)
	f.call("POST", "admin/routes", input, 204, nil)
	f.call("POST", "admin/routes", input, 409, nil)
	const host = "web.apps.example.org"
	dst, err := f.s.upstream(t.Context(), host)
	if err != nil || dst.Host != "192.0.2.22:30808" {
		t.Fatal(dst, err)
	}
	f.exec(`UPDATE nodes SET last_heartbeat_at=now()-interval '1 hour'`)
	if _, err = f.s.upstream(t.Context(), host); err == nil {
		t.Fatal("offline backend accepted")
	}
	f.call("DELETE", "admin/routes/"+host, "", 204, nil)
}

func TestCreateReplayKeepsReservation(t *testing.T) {
	f := workspaceSetup(t)
	node := f.s.cfg.AgentID
	env := f.create("lost-report")
	task := f.lease(node, "CREATE")
	f.exec(`UPDATE operations SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, task.ID)
	replay := f.lease(node, "CREATE")
	if replay.ID != task.ID || replay.LeaseToken == task.LeaseToken {
		t.Fatal("expected a new lease on the same operation")
	}
	// Even an older agent's Cleaned flag cannot release an earlier attempt.
	f.finish(replay, "FAILED")
	var retained bool
	err := f.s.store.Pool.QueryRow(t.Context(), `SELECT count(*)=1 FROM resource_reservations r
		JOIN fleet_alerts a USING (environment_id) WHERE r.environment_id=$1 AND r.state='ACTIVE'
		AND a.code='CREATE_RECONCILIATION_REQUIRED'`, env).Scan(&retained)
	if err != nil || !retained {
		t.Fatal("missing reservation or alert", err)
	}
	f.call("POST", "operations/"+task.ID+"/actions/retry", "{}", 409, nil)
	f.call("DELETE", "environments/"+env, "", 202, nil)
	f.finish(f.lease(node, "DELETE"), "DELETED")
}

func TestWorkspaceColdMove(t *testing.T) {
	f := workspaceSetup(t)
	ctx, node := t.Context(), f.s.cfg.AgentID
	f.exec(`UPDATE environment_templates SET security_policy=security_policy||'{"volumePath":"/data"}' WHERE id='tpl_nginx'`)
	env := f.create("primary")
	f.finish(f.lease(node, "CREATE"), "RUNNING")
	const dest = "spare"
	f.call("POST", "admin/nodes", `{"id":"spare","region":"west"}`, 200, nil)
	f.register(dest)
	path := "environments/" + env
	stop := func() {
		f.call("POST", path+"/actions/stop", "{}", 202, nil)
		f.finish(f.lease(node, "STOP"), "STOPPED")
	}
	move := func(name, id string, status int) string {
		t.Helper()
		var accepted store.Accepted
		body := fmt.Sprintf(`{"name":%q,"backupId":%q,"nodeId":"spare","migrate":true}`, name, id)
		f.call("POST", path+"/actions/clone", body, status, &accepted)
		return accepted.EnvironmentID
	}
	hot := f.backup(env, true, true)
	stop()
	move("bad-hot", hot, 409)
	move("bad-local", f.backup(env, false, true), 409)
	move("old-agent", f.backup(env, true, false), 409)
	f.call("POST", "admin/tools", fmt.Sprintf(`{"kind":"BACKUP","environmentId":%q,"remote":true}`, env), 202, nil)
	drift := f.tool("BACKUP")
	f.exec(`UPDATE environments SET stopped_at=clock_timestamp() WHERE id=$1`, env)
	f.finishArchive(drift, true)
	move("changed-stop", drift.Tool.BackupID, 409)
	var backups struct{ Items []backupEntry }
	f.call("GET", "admin/"+path+"/backups", "", 200, &backups)
	if len(backups.Items) != 4 {
		t.Fatal(backups.Items)
	}
	for _, b := range backups.Items {
		if b.Remote && (b.Cold || b.CurrentCold) {
			t.Fatalf("unconfirmed snapshot accepted as cold: %+v", b)
		}
	}
	old := f.backup(env, true, true)
	f.call("POST", path+"/actions/start", "{}", 202, nil)
	f.finish(f.lease(node, "START"), "RUNNING")
	stop()
	move("bad-stale", old, 409)
	backup := f.backup(env, true, true)
	f.exec(`INSERT INTO ingress_routes(hostname,tenant_id,project_id,environment_id,port_name) VALUES('web.apps.example.org','tnt_demo','prj_demo',$1,'http')`, env)
	check := func(expected string, quota int64) {
		t.Helper()
		var actual string
		if err := f.s.store.Pool.QueryRow(ctx, `SELECT environment_id FROM ingress_routes`).Scan(&actual); err != nil || actual != expected {
			t.Fatal("incorrect domain owner", actual, err)
		}
		q, err := f.s.store.GetQuota(ctx, "tnt_demo", "prj_demo")
		if err != nil || q.Reserved.Environments != quota {
			t.Fatal(q, err)
		}
	}
	target := move("failed", backup, 202)
	check(env, 2)
	move("concurrent", backup, 409)
	f.call("DELETE", path, "", 409, nil)
	f.call("POST", path+"/actions/start", "{}", 409, nil)
	f.call("POST", "admin/tools", fmt.Sprintf(`{"kind":"DROP_BACKUP","environmentId":%q,"backupId":%q}`, env, backup), 409, nil)
	task := f.lease(dest, "CREATE")
	if task.EnvironmentID != target || task.InitialRestore == nil || task.InitialRestore.SourceEnvironmentID != env || task.InitialRestore.BackupID != backup || !task.InitialRestore.Remote {
		t.Fatal(task)
	}
	f.finish(task, "FAILED")
	check(env, 1)
	// Simulate an inconsistent catalog: this must not lease a blank environment.
	lost := f.backup(env, true, true)
	move("lost", lost, 202)
	f.exec(`DELETE FROM tool_backups WHERE id=$1`, lost)
	if task, err := f.s.store.LeaseTask(ctx, dest, time.Now().Add(-time.Minute)); err != nil || task != nil {
		t.Fatal(task, err)
	}
	check(env, 1)
	// If the archive disappears after the first delivery the node can already
	// hold restored data. Only an explicit deletion can release that capacity.
	late := f.backup(env, true, true)
	target = move("lost-late", late, 202)
	task = f.lease(dest, "CREATE")
	f.exec(`UPDATE operations SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, task.ID)
	f.exec(`DELETE FROM tool_backups WHERE id=$1`, late)
	if task, err := f.s.store.LeaseTask(ctx, dest, time.Now().Add(-time.Minute)); err != nil || task != nil {
		t.Fatal(task, err)
	}
	check(env, 2)
	f.call("DELETE", "environments/"+target, "", 202, nil)
	f.finish(f.lease(dest, "DELETE"), "DELETED")
	check(env, 1)
	// Queued migrations from before an upgrade must still have proof at lease time.
	unproven := f.backup(env, true, true)
	move("unproven", unproven, 202)
	f.exec(`UPDATE tool_backups SET cold=false,source_stopped_at=NULL WHERE id=$1`, unproven)
	if task, err := f.s.store.LeaseTask(ctx, dest, time.Now().Add(-time.Minute)); err != nil || task != nil {
		t.Fatal(task, err)
	}
	check(env, 1)
	target = move("secondary", backup, 202)
	f.finish(f.lease(dest, "CREATE"), "RUNNING")
	check(target, 2)
	src, err := f.s.store.GetEnvironment(ctx, "tnt_demo", "prj_demo", env)
	if err != nil || src.Status.Phase != "STOPPED" {
		t.Fatal(src, err)
	}
	f.call("POST", "environments/"+target+"/actions/stop", "{}", 202, nil)
	f.finish(f.lease(dest, "STOP"), "STOPPED")
	restore := fmt.Sprintf(`{"kind":"RESTORE","environmentId":%q,"sourceEnvironmentId":%q,"backupId":%q}`, target, env, backup)
	f.call("POST", "admin/tools", restore, 202, nil)
	tool, err := f.s.leaseTool(ctx, dest)
	if err != nil || tool == nil || tool.Tool.ArchiveEnvironment() != env || tool.Tool.EnvironmentID != target {
		t.Fatal(tool, err)
	}
	f.archiveResult(tool)
}

func TestWorkspaceColdBackupAfterRollback(t *testing.T) {
	for _, tc := range []struct{ action, body string }{
		{"REINSTALL", "{}"},
		{"PORTS", `{"ports":[{"name":"http","containerPort":8080,"protocol":"TCP","exposure":"NONE"}]}`},
	} {
		t.Run(tc.action, func(t *testing.T) {
			f := workspaceSetup(t)
			node := f.s.cfg.AgentID
			f.exec(`UPDATE environment_templates SET security_policy=security_policy||'{"volumePath":"/data"}' WHERE id='tpl_nginx'`)
			env := f.create("primary")
			f.finish(f.lease(node, "CREATE"), "RUNNING")
			f.call("POST", "admin/nodes", `{"id":"spare","region":"west"}`, 200, nil)
			f.register("spare")
			path := "environments/" + env + "/actions/"
			f.call("POST", path+"stop", "{}", 202, nil)
			f.finish(f.lease(node, "STOP"), "STOPPED")
			old := f.backup(env, true, true)
			f.call("POST", path+strings.ToLower(tc.action), tc.body, 202, nil)
			task := f.lease(node, tc.action)
			var stale bool
			if err := f.s.store.Pool.QueryRow(t.Context(), `SELECT b.source_stopped_at<>e.stopped_at
				FROM tool_backups b JOIN environments e ON b.environment_id=e.id WHERE b.id=$1`, old).Scan(&stale); err != nil || !stale {
				t.Fatalf("snapshot still valid at rebuild lease: %v", err)
			}
			if err := f.s.store.ReportTask(t.Context(), node, task.ID, task.LeaseToken, nil,
				&model.TaskResult{RolledBack: true, Phase: "STOPPED"}); err != nil {
				t.Fatal(err)
			}
			move := func(id string, want int) {
				t.Helper()
				body := fmt.Sprintf(`{"name":"secondary","backupId":%q,"nodeId":"spare","migrate":true}`, id)
				f.callRevision("POST", path+"clone", body, 3, want, nil)
			}
			move(old, 409)
			fresh := f.backup(env, true, true)
			move(fresh, 202)
			target := f.lease("spare", "CREATE")
			if target.InitialRestore == nil || target.InitialRestore.BackupID != fresh {
				t.Fatal("migration did not use the post-rollback backup")
			}
			f.finish(target, "RUNNING")
		})
	}
}

func TestWorkspaceCloneAPI(t *testing.T) {
	f := workspaceSetup(t)
	id := f.create("source")
	f.finish(f.lease(f.s.cfg.AgentID, "CREATE"), "RUNNING")
	token := tokenFor(t, f.h, f.s.cfg)
	path := "/api/v1/environments/" + id + "/actions/clone"
	const rev = `"revision-1"`
	for _, tc := range []struct {
		tag, extra string
		status     int
	}{
		{"", "", 428}, {`"revision-2"`, "", 412}, {rev, `,"migrate":true`, 403}, {rev, `,"backupId":"forbidden"`, 403}, {rev, "", 202},
	} {
		key := identity.New("key")
		body := `{"name":"clone"` + tc.extra + `}`
		w := request(f.h, "POST", path, token, key, tc.tag, body)
		if w.Code != tc.status {
			t.Fatal(w.Code, w.Body)
		}
		if tc.status == 202 {
			replay := request(f.h, "POST", path, token, key, tc.tag, body)
			if replay.Code != 202 || !bytes.Equal(w.Body.Bytes(), replay.Body.Bytes()) {
				t.Fatal("idempotency", replay.Body)
			}
		}
	}
	task := f.lease(f.s.cfg.AgentID, "CREATE")
	if task.EnvironmentID == id || task.InitialRestore != nil || task.Spec.Name != "clone" || task.Spec.Callback != nil || task.Spec.ClientReferenceID != "" {
		t.Fatal(task)
	}
}
