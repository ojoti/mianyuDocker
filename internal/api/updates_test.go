package api

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/release"
)

func TestUpdateQueue(t *testing.T) {
	db := testDatabase(t)
	cfg := testConfig()
	cfg.ConsolePassword = identity.New("password")
	h := consoleHandler(cfg, db)
	token := tokenFor(t, h, cfg)
	const path = "/api/v1/admin/updates"
	if w := request(h, "GET", path, token, "", "", ""); w.Code != 403 {
		t.Fatalf("OAuth client must not access update queue: %d", w.Code)
	}
	login := browserRequest(h, "POST", "/console/login", fmt.Sprintf(`{"username":"admin","password":%q}`, cfg.ConsolePassword), nil, "")
	if login.Code != 204 {
		t.Fatal(login.Code)
	}
	cookie := login.Result().Cookies()[0]
	get := browserRequest(h, "GET", "/console"+path, "", cookie, "")
	var state struct {
		Current string
		Enabled bool
		Status  string
	}
	if get.Code != 200 || json.Unmarshal(get.Body.Bytes(), &state) != nil || state.Enabled || state.Current != release.Current || state.Status != "IDLE" {
		t.Fatalf("unexpected worker status: %s", get.Body)
	}
	queue := func(payload string, want int) {
		t.Helper()
		got := browserRequest(h, "POST", "/console"+path, payload, cookie, "")
		if got.Code != want {
			t.Fatalf("unexpected queue response %d, want %d: %s", got.Code, want, got.Body)
		}
	}
	const rollback = `{"action":"rollback","snapshot":"20270101T120000Z-deadbeef","confirm":true}`
	queue(rollback, 409)
	if _, err := db.Pool.Exec(t.Context(), `UPDATE platform_update SET heartbeat=now(),snapshot='20270101T120000Z-deadbeef'`); err != nil {
		t.Fatal(err)
	}
	queue(`{"action":"rollback","snapshot":"20270101T120000Z-deadbeef"}`, 400)
	queue(`{"action":"rollback","snapshot":"../snapshot","confirm":true}`, 400)
	queue(`{"action":"rollback","snapshot":"20270101T120000Z-deadbeee","confirm":true}`, 409)
	queue(rollback, 202)
	queue(rollback, 409)
	var audit int
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM audit_logs WHERE action='SYSTEM_ROLLBACK'`).Scan(&audit); err != nil || audit != 1 {
		t.Fatal("expected one audit record", audit, err)
	}
}
