package api

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/identity"
)

func TestWorkspaceBrowser(t *testing.T) {
	if os.Getenv("TEST_CONSOLE_BROWSER") == "" {
		t.Skip("set TEST_CONSOLE_BROWSER to a Chrome executable and install playwright-core")
	}
	ctx, db, cfg := t.Context(), testDatabase(t), testConfig()
	cfg.ConsolePassword, cfg.AgentToken = identity.New("password"), identity.New("agent")
	cfg.NodeOfflineAfter = 5 * time.Minute
	// Give the seeded template a volume so batch-created environments can be snapshotted.
	if _, err := db.Pool.Exec(ctx, `UPDATE environment_templates SET security_policy=security_policy||'{"volumePath":"/workspace"}'::jsonb WHERE id='tpl_nginx'`); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(consoleHandler(cfg, db))
	defer server.Close()
	cmd := exec.CommandContext(ctx, "node", "../../scripts/workspace-test.cjs", server.URL)
	cmd.Env = append(os.Environ(), "TEST_CONSOLE_PASSWORD="+cfg.ConsolePassword, "TEST_AGENT_TOKEN="+cfg.AgentToken)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Log(string(out))
}
