package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mianyu-cloud/mianyu-docker/internal/auth"
	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

func TestToolsSealedPayload(t *testing.T) {
	s := &Server{cfg: testConfig()}
	data, err := s.sealTool("job1", model.ToolRequest{Command: "private-value"})
	if err != nil || bytes.Contains(data, []byte("private-value")) {
		t.Fatal("unsealed request", err)
	}
	var q model.ToolRequest
	if s.openTool("job2", data, &q) == nil || s.openTool("result:job1", data, &q) == nil {
		t.Fatal("tool envelope bound to wrong job")
	}
	if err = s.openTool("job1", data, &q); err != nil || q.Command != "private-value" {
		t.Fatal("cannot read request", err)
	}
}

func TestToolsPostgres(t *testing.T) {
	ctx, db, cfg := t.Context(), testDatabase(t), testConfig()
	cfg.ConsolePassword = identity.New("pw")
	server := NewServer(cfg, db, auth.NewTokenService(cfg.JWTSecret), slog.Default())
	h := server.routes()
	login := browserRequest(h, "POST", "/console/login", fmt.Sprintf(`{"username":"admin","password":%q}`, cfg.ConsolePassword), nil, "")
	if login.Code != 204 {
		t.Fatal(login.Body)
	}
	cookie := login.Result().Cookies()[0]
	token := tokenFor(t, h, cfg)
	if w := request(h, "POST", "/api/v1/admin/tools", token, "deny", "", "{}"); w.Code != 403 {
		t.Fatal("OAuth client gained tools access", w.Code)
	}
	admin := func(method, path, key, body string, status int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "/console/api/v1/admin/"+path, strings.NewReader(body))
		r.AddCookie(cookie)
		r.Header.Set("X-Mianyu-Console", "1")
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("admin %s expected %d, got %d: %s", path, status, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	if err := db.RegisterNode(ctx, model.NodeRegistration{ID: cfg.AgentID, Name: "tools", Capacity: model.NodeCapacity{CPUMilli: 2000, MemoryMiB: 2048}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE environment_templates SET security_policy=security_policy||'{"volumePath":"/workspace"}'::jsonb WHERE id='tpl_nginx'`); err != nil {
		t.Fatal(err)
	}
	created := request(h, "POST", projectPath+"/environments", token, "create", "", createPayload)
	var accepted store.Accepted
	if created.Code != 202 || json.Unmarshal(created.Body.Bytes(), &accepted) != nil {
		t.Fatal(created.Body)
	}
	env := accepted.EnvironmentID
	tasks := "/internal/v1/agents/" + cfg.AgentID + "/tasks/"
	lease := func(want string) model.AgentTask {
		t.Helper()
		w := request(h, "POST", tasks+"lease", cfg.AgentToken, "", "", "")
		var task model.AgentTask
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil || task.Action != want {
			t.Fatalf("lease %s: %d %s", want, w.Code, w.Body)
		}
		return task
	}
	finish := func(task model.AgentTask, result model.TaskResult, status int) {
		t.Helper()
		result.LeaseToken = task.LeaseToken
		body, _ := json.Marshal(result)
		w := request(h, "POST", tasks+task.ID+"/result", cfg.AgentToken, "", "", string(body))
		if w.Code != status {
			t.Fatalf("finish %s: %d %s", task.Action, w.Code, w.Body)
		}
	}
	first := lease("CREATE")
	if first.Spec.VolumePath != "/workspace" {
		t.Fatal("missing test mount")
	}
	finish(first, model.TaskResult{Success: true, Phase: "RUNNING"}, 204)
	admin("POST", "tools", "no-node", `{"kind":"IMAGE_LIST","nodeId":"retired"}`, 503)
	admin("POST", "tools", "bad", fmt.Sprintf(`{"kind":"READ","environmentId":%q,"path":"../bad"}`, env), 400)
	body := fmt.Sprintf(`{"kind":"TERMINAL","environmentId":%q,"command":"echo private-command"}`, env)
	id := admin("POST", "tools", "one", body, 202)
	if !bytes.Equal(id, admin("POST", "tools", "one", body, 202)) {
		t.Fatal("idempotent retry returned another job")
	}
	admin("POST", "tools", "one", strings.Replace(body, "echo", "printf", 1), 409)
	admin("POST", "tools", "two", body, 409)
	task := lease("TOOL")
	if task.Tool.Command != "echo private-command" || task.Spec.VolumePath != "/workspace" || task.Spec.ResolvedImage != "" {
		t.Fatal("wrong tool lease")
	}
	if !bytes.Contains(id, []byte(task.ID)) {
		t.Fatal("wrong lease id")
	}
	wrong := task
	wrong.LeaseToken = "stale"
	finish(wrong, model.TaskResult{}, 409)
	if w := request(h, "POST", "/api/v1/environments/"+env+"/actions/stop", token, "stop-early", "", "{}"); w.Code != 409 {
		t.Fatal("operation while busy", w.Code)
	}
	result := model.TaskResult{Success: true, Tool: &model.ToolResult{Output: "private-response"}}
	finish(task, result, 204)
	finish(task, result, 204)
	answer := admin("GET", "tools/"+task.ID, "", "", 200)
	if !bytes.Contains(answer, []byte("private-response")) {
		t.Fatal("missing result", string(answer))
	}
	var sealed []byte
	err := db.Pool.QueryRow(ctx, `SELECT result_cipher FROM tool_jobs WHERE id=$1 AND request_cipher IS NULL`, task.ID).Scan(&sealed)
	if err != nil || bytes.Contains(sealed, []byte("private-response")) {
		t.Fatal("result cleanup or sealing failed", err)
	}
	envPath := "environments/" + env
	admin("PUT", envPath+"/backup-schedule", "", `{"everyHours":24,"remote":true}`, 204)
	if _, err = db.Pool.Exec(ctx, `UPDATE tool_schedules SET next_run=now()-interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	task = lease("TOOL")
	if task.Tool.Kind != "BACKUP" || !task.Tool.Remote {
		t.Fatal("schedule did not create backup")
	}
	backup := task.Tool.BackupID
	v := &model.ToolResult{BackupID: backup, Size: 2048, Digest: strings.Repeat("a", 64)}
	finish(task, model.TaskResult{Success: true, Tool: v}, 204)
	list := admin("GET", envPath+"/backups", "", "", 200)
	if !bytes.Contains(list, []byte(backup)) || !bytes.Contains(list, []byte(`"scheduled":true`)) {
		t.Fatal(string(list))
	}
	restore := fmt.Sprintf(`{"kind":"RESTORE","environmentId":%q,"backupId":%q}`, env, backup)
	admin("POST", "tools", "restore", restore, 409)
	if w := request(h, "POST", "/api/v1/environments/"+env+"/actions/stop", token, "stop", "", "{}"); w.Code != 202 {
		t.Fatal(w.Body)
	}
	finish(lease("STOP"), model.TaskResult{Success: true, Phase: "STOPPED"}, 204)
	admin("POST", "tools", "restore", restore, 202)
	task = lease("TOOL")
	if !task.Tool.Remote || task.Tool.Digest != v.Digest {
		t.Fatal("missing verified backup metadata")
	}
	finish(task, model.TaskResult{Success: true, Tool: v}, 204)
	admin("POST", "tools", "drop", strings.Replace(restore, "RESTORE", "DROP_BACKUP", 1), 202)
	finish(lease("TOOL"), model.TaskResult{Success: true, Tool: v}, 204)
	admin("POST", "tools", "missing", restore, 404)
	admin("PUT", envPath+"/backup-schedule", "", `{"everyHours":0}`, 204)
	admin("POST", "tools", "images", fmt.Sprintf(`{"kind":"IMAGE_LIST","nodeId":%q}`, cfg.AgentID), 202)
	task = lease("TOOL")
	if _, err = db.Pool.Exec(ctx, `UPDATE tool_jobs SET deadline=now()-interval '1 second' WHERE id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}
	if w := request(h, "POST", tasks+"lease", cfg.AgentToken, "", "", ""); w.Code != 204 {
		t.Fatal("expired task replayed", w.Code)
	}
	if !bytes.Contains(admin("GET", "tools/"+task.ID, "", "", 200), []byte("TOOL_TIMEOUT")) {
		t.Fatal("missing timeout")
	}
	finish(task, result, 409)
}
