package api

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

func TestToolsBrowser(t *testing.T) {
	if os.Getenv("TEST_CONSOLE_BROWSER") == "" {
		t.Skip("set TEST_CONSOLE_BROWSER to a Chrome executable and install playwright-core")
	}
	db := testDatabase(t)
	cfg := testConfig()
	cfg.ConsolePassword, cfg.AgentToken = identity.New("password"), identity.New("agent")
	cfg.NodeOfflineAfter = 5 * time.Minute
	ctx := t.Context()
	if err := db.RegisterNode(ctx, model.NodeRegistration{ID: cfg.AgentID, Name: "tool-node",
		Capacity: model.NodeCapacity{CPUMilli: 2000, MemoryMiB: 2048}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE environment_templates SET security_policy=security_policy||'{"volumePath":"/workspace"}'::jsonb WHERE id='tpl_nginx'`); err != nil {
		t.Fatal(err)
	}
	h := consoleHandler(cfg, db)
	if w := request(h, "POST", projectPath+"/environments", tokenFor(t, h, cfg), "browser", "", createPayload); w.Code != 202 {
		t.Fatal(w.Code, w.Body)
	}
	task, err := db.LeaseTask(ctx, cfg.AgentID, time.Now().Add(-cfg.NodeOfflineAfter))
	if err != nil || task == nil || task.Spec.VolumePath != "/workspace" {
		t.Fatal("test environment not created", err)
	}
	if err := db.ReportTask(ctx, cfg.AgentID, task.ID, task.LeaseToken, nil, &model.TaskResult{Success: true, Phase: "RUNNING"}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	defer server.Close()
	cmd := exec.CommandContext(ctx, "node", "../../scripts/tools-test.cjs", server.URL)
	cmd.Env = append(os.Environ(), "TEST_CONSOLE_PASSWORD="+cfg.ConsolePassword, "TEST_AGENT_TOKEN="+cfg.AgentToken)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Log(string(out))
}
