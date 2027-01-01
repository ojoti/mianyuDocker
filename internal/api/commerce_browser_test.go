package api

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"

	"github.com/mianyu-cloud/mianyu-docker/internal/identity"
)

func TestCommerceBrowser(t *testing.T) {
	if os.Getenv("TEST_CONSOLE_BROWSER") == "" {
		t.Skip("set TEST_CONSOLE_BROWSER to a Chrome executable and install playwright-core")
	}
	db := testDatabase(t)
	cfg := testConfig()
	cfg.ConsolePassword, cfg.AgentToken = identity.New("password"), identity.New("agent")
	server := httptest.NewUnstartedServer(nil)
	cfg.PublicBaseURL = "http://" + server.Listener.Addr().String()
	server.Config.Handler = consoleHandler(cfg, db)
	server.Start()
	defer server.Close()
	cmd := exec.CommandContext(t.Context(), "node", "../../scripts/commerce-test.cjs", server.URL)
	cmd.Env = append(os.Environ(), "TEST_CONSOLE_PASSWORD="+cfg.ConsolePassword, "TEST_AGENT_TOKEN="+cfg.AgentToken)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Log(string(out))
}
