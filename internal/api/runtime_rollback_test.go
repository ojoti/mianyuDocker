package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

func TestRuntimeQuotaRollbackAndCleanup(t *testing.T) {
	db := testDatabase(t)
	cfg, ctx := testConfig(), t.Context()
	h := consoleHandler(cfg, db)
	token := tokenFor(t, h, cfg)
	node := model.NodeRegistration{ID: cfg.AgentID, Name: "limits", Capacity: model.NodeCapacity{
		CPUMilli: 2000, MemoryMiB: 2048, EphemeralDiskGiB: 6,
	}}
	register := func() {
		t.Helper()
		if err := db.RegisterNode(ctx, node); err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, path, etag, body string, status int, out any) {
		t.Helper()
		cred := token
		if strings.HasPrefix(path, "/internal/") {
			cred = cfg.AgentToken
		}
		w := request(h, method, path, cred, identity.New("k"), etag, body)
		if w.Code != status {
			t.Fatalf("%s %s expected %d got %d %s", method, path, status, w.Code, w.Body)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
	}
	register()
	const path = projectPath + "/environments"
	const agents = "/internal/v1/agents/local-node-1/"
	payload := `{"uploadMbps":5,"downloadMbps":10,"volumeGiB":4,` + createPayload[1:]
	call("POST", path, "", payload, 400, nil)
	if _, err := db.Pool.Exec(ctx, `UPDATE environment_templates SET security_policy=security_policy || '{"volumePath":"/work"}' WHERE id='tpl_nginx'`); err != nil {
		t.Fatal(err)
	}
	call("POST", path, "", payload, 422, nil)
	node.Capabilities.Bandwidth = true
	register()
	call("POST", path, "", payload, 422, nil)
	node.Capabilities.VolumeQuota = true
	register()
	_, err := db.ChangeFleet(ctx, cfg.AgentID, store.FleetPolicy{ID: cfg.AgentID, PortStart: 25201, PortEnd: 25204},
		store.AuditLogEntry{TenantID: cfg.APITenantID, ProjectID: cfg.APIProjectID, ActorType: "admin", ActorID: "test", Action: "NODE_UPDATE"})
	if err != nil {
		t.Fatal(err)
	}
	var accepted store.Accepted
	call("POST", path, "", payload, 202, &accepted)
	call("POST", path, "", strings.Replace(payload, "test-web", "second", 1), 503, nil)
	lease := func(action string) model.AgentTask {
		t.Helper()
		var task model.AgentTask
		call("POST", agents+"tasks/lease?lane=logs", "", "", 204, nil)
		call("POST", agents+"tasks/lease?lane=work", "", "", 200, &task)
		if task.Action != action || task.EnvironmentID != accepted.EnvironmentID || task.Spec.UploadMbps != 5 ||
			task.Spec.DownloadMbps != 10 || task.Spec.VolumeGiB != 4 {
			t.Fatalf("invalid %s task %+v", action, task)
		}
		return task
	}
	reply := func(task model.AgentTask, success, rolledBack bool, phase string, code int) {
		t.Helper()
		body, err := json.Marshal(model.TaskResult{LeaseToken: task.LeaseToken, Success: success, RolledBack: rolledBack,
			Phase: phase, Endpoints: []model.Endpoint{{Name: "http", HostPort: 25201}}})
		if err != nil {
			t.Fatal(err)
		}
		call("POST", agents+"tasks/"+task.ID+"/result", "", string(body), code, nil)
	}
	checkQuota := func(disk int64) {
		t.Helper()
		q, err := db.GetQuota(ctx, cfg.APITenantID, cfg.APIProjectID)
		if err != nil || q.Reserved.EphemeralDiskGiB != disk {
			t.Fatalf("expected disk=%d got %+v err=%v", disk, q, err)
		}
	}
	task := lease("CREATE")
	reply(task, false, true, "RUNNING", 400)
	reply(task, true, false, "RUNNING", 204)
	checkQuota(4)
	env := "/api/v1/environments/" + accepted.EnvironmentID
	call("POST", env+"/actions/ports", `"revision-1"`,
		`{"ports":[{"name":"http","containerPort":8080,"protocol":"TCP","exposure":"NONE"}]}`, 202, nil)
	task = lease("PORTS")
	if task.PreviousSpec == nil || task.PreviousSpec.HostPorts["http"] != 25201 || len(task.Spec.HostPorts) != 0 {
		t.Fatal("missing or incorrect previous revision", task)
	}
	reply(task, false, true, "RUNNING", 204)
	reply(task, false, true, "RUNNING", 204)
	var op model.Operation
	call("GET", "/api/v1/operations/"+task.ID, "", "", 200, &op)
	if op.Status != "FAILED" || op.Error == nil || op.Error.Code != "REBUILD_ROLLED_BACK" || op.Error.Retryable {
		t.Fatal("rollback result misreported", op)
	}
	var current model.Environment
	call("GET", env, "", "", 200, &current)
	if current.Status.ObservedRevision != 3 || current.Revision != 3 || current.Spec.HostPorts["http"] != 25201 ||
		current.Status.Phase != "RUNNING" || len(current.Status.Endpoints) != 1 || current.Status.Endpoints[0].HostPort != 25201 {
		t.Fatalf("inconsistent restored environment %+v", current)
	}
	var held bool
	err = db.Pool.QueryRow(ctx, `SELECT NOT pending_release FROM fleet_port_leases WHERE environment_id=$1 AND host_port=25201`, accepted.EnvironmentID).Scan(&held)
	if err != nil || !held {
		t.Fatal("old port was released", err)
	}
	requestBody := fmt.Sprintf(`[%q,"env_unknown"]`, accepted.EnvironmentID)
	var targets []model.CleanupTarget
	call("POST", agents+"cleanup", "", requestBody, 200, &targets)
	if len(targets) != 0 {
		t.Fatal("live environment authorized for cleanup")
	}
	call("DELETE", env, "", "", 202, nil)
	reply(lease("DELETE"), true, false, "DELETED", 204)
	checkQuota(0)
	call("POST", agents+"cleanup", "", requestBody, 200, &targets)
	if len(targets) != 0 {
		t.Fatal("freshly deleted environment authorized for cleanup")
	}
	if _, err = db.Pool.Exec(ctx, `UPDATE environments SET deleted_at=now()-interval '70 minutes' WHERE id=$1`, accepted.EnvironmentID); err != nil {
		t.Fatal(err)
	}
	wrong, err := db.CleanupTargets(ctx, "other", []string{accepted.EnvironmentID}, time.Now().Add(-time.Minute))
	if err != nil || len(wrong) != 0 {
		t.Fatal("wrong node could clean deleted resources", wrong, err)
	}
	call("POST", agents+"cleanup", "", requestBody, 200, &targets)
	if len(targets) != 1 || targets[0].EnvironmentID != accepted.EnvironmentID || !targets[0].Volume {
		t.Fatalf("unexpected cleanup authorization %+v", targets)
	}
}

func TestRuntimeLogReplicas(t *testing.T) {
	db := testDatabase(t)
	cfg, ctx := testConfig(), t.Context()
	reader, poller, writer := consoleHandler(cfg, db), consoleHandler(cfg, db), consoleHandler(cfg, db)
	token := tokenFor(t, reader, cfg)
	if err := db.RegisterNode(ctx, model.NodeRegistration{ID: cfg.AgentID, Name: "logs", Capacity: model.NodeCapacity{CPUMilli: 1500, MemoryMiB: 2048}}); err != nil {
		t.Fatal(err)
	}
	w := request(reader, "POST", projectPath+"/environments", token, "new", "", createPayload)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body)
	}
	task, err := db.LeaseTask(ctx, cfg.AgentID, time.Now().Add(-time.Minute))
	if err != nil || task == nil {
		t.Fatal("missing task", err)
	}
	if err := db.ReportTask(ctx, cfg.AgentID, task.ID, task.LeaseToken, nil, &model.TaskResult{Success: true, Phase: "RUNNING"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- request(reader, "GET", "/api/v1/environments/"+task.EnvironmentID+"/logs?limit=30", token, "", "", "")
	}()
	const path = "/internal/v1/agents/local-node-1/tasks/"
	var log model.AgentTask
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		w := request(poller, "POST", path+"lease?lane=logs", cfg.AgentToken, "", "", "")
		if w.Code == 204 {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &log) != nil {
			t.Fatal(w.Code, w.Body)
		}
		break
	}
	if log.Action != "LOGS" || log.LogLimit != 30 || log.EnvironmentID != task.EnvironmentID {
		t.Fatalf("bad log lease %+v", log)
	}
	var cipher []byte
	if err := db.Pool.QueryRow(ctx, `SELECT payload FROM log_requests WHERE id=$1`, log.ID).Scan(&cipher); err != nil ||
		bytes.Contains(cipher, []byte(log.LeaseToken)) || bytes.Contains(cipher, []byte(`"LOGS"`)) {
		t.Fatal("invalid request ciphertext", err)
	}
	if w := request(writer, "POST", path+"lease?lane=logs", cfg.AgentToken, "", "", ""); w.Code != 204 {
		t.Fatal("lease was issued twice", w.Code)
	}
	reply := func(lease string, code int) {
		t.Helper()
		body := fmt.Sprintf(`{"leaseToken":%q,"success":true,"logs":["ready"]}`, lease)
		if w := request(writer, "POST", path+log.ID+"/result", cfg.AgentToken, "", "", body); w.Code != code {
			t.Fatal("unexpected reply", w.Code, w.Body)
		}
	}
	reply("wrong", 409)
	reply(log.LeaseToken, 204)
	w = <-done
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"ready"`) {
		t.Fatal(w.Code, w.Body)
	}
	reply(log.LeaseToken, 409)
	var remaining int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM log_requests`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal("log result was retained", err)
	}
}
