package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

func TestFleet(t *testing.T) {
	db := testDatabase(t)
	ctx := context.Background()
	cfg := testConfig()
	cfg.ConsolePassword = identity.New("password")
	h := consoleHandler(cfg, db)
	token := tokenFor(t, h, cfg)
	login := browserRequest(h, "POST", "/console/login", fmt.Sprintf(`{"username":"admin","password":%q}`, cfg.ConsolePassword), nil, "")
	if login.Code != 204 {
		t.Fatal(login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]
	admin := func(method, path, body string, status int, out any) {
		t.Helper()
		w := browserRequest(h, method, "/console/api/v1/admin/nodes"+path, body, cookie, "")
		if w.Code != status {
			t.Fatalf("%s %s: expected %d, got %d: %s", method, path, status, w.Code, w.Body)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
	}
	call := func(method, path, cred, body string, status int, out any) {
		t.Helper()
		w := request(h, method, path, cred, identity.New("k"), "", body)
		if w.Code != status {
			t.Fatalf("%s %s: expected %d got %d: %s", method, path, status, w.Code, w.Body)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
	}
	const agent = "/internal/v1/agents/"
	const remote = agent + "east-1/"
	const policy = `{"id":"east-1","region":"east","cpuPercent":150,"portStart":21991,"portEnd":21991}`
	const reg = `{"id":"east-1","name":"worker","capacity":{"cpuMilli":1000,"memoryMiB":2048}}`
	var key struct {
		Token string `json:"token"`
	}
	call(http.MethodGet, "/api/v1/admin/nodes", token, "", 403, nil)
	call("POST", agent+"register", cfg.AgentToken, reg, 401, nil)
	admin("POST", "", policy, 200, &key)
	admin("POST", "", policy, 409, nil)
	call("POST", agent+cfg.AgentID+"/heartbeat", key.Token, "", 401, nil)
	call("POST", agent+"register", key.Token, reg, 204, nil)
	call("POST", remote+"heartbeat", cfg.AgentToken, "", 401, nil)
	call("POST", remote+"heartbeat", key.Token, "", 204, nil)
	call("GET", "/readyz", "", "", 200, nil)
	var overview struct {
		Node store.FleetNode `json:"node"`
	}
	call("GET", "/api/v1/overview", token, "", 200, &overview)
	if overview.Node.ID != "east-1" || overview.Node.Allocatable.CPUMilli != 1500 || overview.Node.PhysicalCPU != 1000 {
		t.Fatalf("overview: %+v", overview)
	}
	admin("PUT", "/east-1", strings.Replace(policy, `"cpuPercent"`, `"maintenance":true,"cpuPercent"`, 1), 204, nil)
	call("POST", agent+"register", key.Token, reg, 204, nil)
	call("GET", "/readyz", "", "", 503, nil)
	const create = projectPath + "/environments"
	payload := strings.Replace(createPayload, `"name"`, `"region":"east","name"`, 1)
	call("POST", create, token, payload, 503, nil)
	admin("PUT", "/east-1", policy, 204, nil)
	call("POST", create, token, strings.Replace(payload, `"east"`, `"west"`, 1), 503, nil)
	var accepted store.Accepted
	call("POST", create, token, payload, 202, &accepted)
	call("POST", create, token, strings.Replace(payload, "test-web", "test-two", 1), 503, nil)
	admin("POST", "/east-1/disable", "", 409, nil)
	admin("PUT", "/east-1", `{"region":"east"}`, 409, nil)
	task := func(action, phase string) {
		t.Helper()
		var item model.AgentTask
		call("POST", remote+"tasks/lease", key.Token, "", 200, &item)
		if item.Action != action || item.EnvironmentID != accepted.EnvironmentID || item.Spec.HostPorts["http"] != 21991 {
			t.Fatalf("task: %s %s %+v", item.Action, item.EnvironmentID, item.Spec.HostPorts)
		}
		body, _ := json.Marshal(model.TaskResult{Success: true, LeaseToken: item.LeaseToken, Phase: phase})
		call("POST", remote+"tasks/"+item.ID+"/result", key.Token, string(body), 204, nil)
	}
	task("CREATE", "RUNNING")
	var targets []model.FleetTarget
	call("POST", remote+"targets", key.Token, "", 200, &targets)
	if len(targets) != 1 || targets[0].EnvironmentID != accepted.EnvironmentID {
		t.Fatalf("targets %+v", targets)
	}
	s := model.FleetSample{FleetTarget: targets[0], ContainerID: "ctr", State: "RUNNING", RXBytes: 1000, TXBytes: 250, CPUPercent: 51.2}
	post := func() {
		t.Helper()
		body, _ := json.Marshal([]model.FleetSample{s})
		call("POST", remote+"samples", key.Token, string(body), 204, nil)
	}
	s.CollectedAt = targets[0].CollectedAt.Add(-15 * time.Second)
	post()
	post()
	s.CollectedAt = targets[0].CollectedAt
	s.RXBytes = 1300
	post()
	var metrics store.FleetMetrics
	env := "/api/v1/environments/" + accepted.EnvironmentID
	call("GET", env+"/metrics?limit=0", token, "", 400, nil)
	call("GET", env+"/metrics", token, "", 200, &metrics)
	if len(metrics.Items) != 2 || metrics.Items[1].RXRate != 20 || metrics.Items[0].CPUPercent != 51.2 ||
		(metrics.RXBytes != 1300 && metrics.RXBytes != 300) {
		t.Fatalf("metrics %+v", metrics)
	}
	s.State = "STOPPED"
	s.RXBytes, s.TXBytes = 0, 0
	call("POST", remote+"targets", key.Token, "", 200, &targets)
	s.FleetTarget = targets[0]
	post()
	task("RESTART", "RUNNING")
	post()
	call("POST", remote+"tasks/lease", key.Token, "", 204, nil)
	var list struct {
		Alerts []store.FleetAlert `json:"alerts"`
	}
	admin("GET", "", "", 200, &list)
	if len(list.Alerts) != 1 || list.Alerts[0].Code != "CONTAINER_EXITED" {
		t.Fatalf("alerts %+v", list)
	}
	call("POST", env+"/actions/stop", token, "{}", 202, nil)
	task("STOP", "STOPPED")
	call("POST", remote+"targets", key.Token, "", 200, &targets)
	s.FleetTarget, s.State = targets[0], "RUNNING"
	post()
	task("STOP", "STOPPED")
	call("DELETE", env, token, "", 202, nil)
	task("DELETE", "DELETED")
	var leases int
	if err := db.Pool.QueryRow(ctx, "SELECT count(*) FROM fleet_port_leases").Scan(&leases); err != nil || leases != 0 {
		t.Fatalf("leases %d: %v", leases, err)
	}
	old := key.Token
	admin("POST", "/east-1/rotate", "", 200, &key)
	call("POST", remote+"heartbeat", old, "", 401, nil)
	call("POST", agent+"register", key.Token, reg, 204, nil)
	if err := db.MarkNodesOffline(ctx, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	admin("GET", "", "", 200, &list)
	if list.Alerts[0].Code != "NODE_OFFLINE" {
		t.Fatalf("expected offline: %+v", list)
	}
	admin("POST", "/east-1/disable", "", 204, nil)
	call("POST", remote+"heartbeat", key.Token, "", 401, nil)
	var logs int
	if err := db.Pool.QueryRow(ctx, "SELECT count(*) FROM audit_logs WHERE resource_type='node'").Scan(&logs); err != nil || logs != 5 {
		t.Fatalf("node audit logs %d: %v", logs, err)
	}
}

func TestFleetPortRevision(t *testing.T) {
	ctx := context.Background()
	db := testDatabase(t)
	cfg := testConfig()
	h := consoleHandler(cfg, db)
	token := tokenFor(t, h, cfg)
	if err := db.RegisterNode(ctx, model.NodeRegistration{ID: cfg.AgentID, Name: "test", Capacity: model.NodeCapacity{CPUMilli: 1500, MemoryMiB: 2048}}); err != nil {
		t.Fatal(err)
	}
	_, err := db.ChangeFleet(ctx, cfg.AgentID, store.FleetPolicy{ID: cfg.AgentID, PortStart: 23110, PortEnd: 23110},
		store.AuditLogEntry{TenantID: cfg.APITenantID, ProjectID: cfg.APIProjectID, ActorType: "admin", ActorID: "test", Action: "NODE_UPDATE"})
	if err != nil {
		t.Fatal(err)
	}
	create := func(name string, status int) store.Accepted {
		t.Helper()
		w := request(h, "POST", projectPath+"/environments", token, identity.New("k"), "", strings.Replace(createPayload, "test-web", name, 1))
		if w.Code != status {
			t.Fatalf("%d: %s", w.Code, w.Body)
		}
		var a store.Accepted
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	env := create("first", 202)
	confirm := func(action string, port int) {
		t.Helper()
		task, err := db.LeaseTask(ctx, cfg.AgentID, time.Now().Add(-cfg.NodeOfflineAfter))
		if err != nil || task == nil || task.Action != action || task.Spec.HostPorts["http"] != port {
			t.Fatalf("bad %s task: %v, %v", action, task, err)
		}
		if err = db.ReportTask(ctx, cfg.AgentID, task.ID, task.LeaseToken, nil, &model.TaskResult{Success: true, Phase: "RUNNING"}); err != nil {
			t.Fatal(err)
		}
	}
	confirm("CREATE", 23110)
	w := request(h, "POST", "/api/v1/environments/"+env.EnvironmentID+"/actions/ports", token, identity.New("k"), `"revision-1"`,
		`{"ports":[{"name":"http","containerPort":8080,"protocol":"TCP","exposure":"NONE"}]}`)
	if w.Code != 202 {
		t.Fatalf("%d: %s", w.Code, w.Body)
	}
	create("second", 503)
	confirm("PORTS", 0)
	create("second", 202)
	confirm("CREATE", 23110)
}
