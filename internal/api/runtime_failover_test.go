package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/store"
)

func TestRuntimePendingFailover(t *testing.T) {
	db := testDatabase(t)
	cfg, ctx := testConfig(), t.Context()
	h := consoleHandler(cfg, db)
	token := tokenFor(t, h, cfg)
	register := func(id, region string, start int) {
		t.Helper()
		action := "NODE_ENROLL"
		if id == cfg.AgentID {
			action = "NODE_UPDATE"
		}
		_, err := db.ChangeFleet(ctx, cfg.AgentID, store.FleetPolicy{ID: id, Region: region, PortStart: start, PortEnd: start + 40},
			store.AuditLogEntry{TenantID: cfg.APITenantID, ProjectID: cfg.APIProjectID, ActorType: "admin", ActorID: "test", Action: action})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.RegisterNode(ctx, model.NodeRegistration{ID: id, Name: id,
			Capacity: model.NodeCapacity{CPUMilli: 30000, MemoryMiB: 32000}}); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	create := func(name, extra string) store.Accepted {
		t.Helper()
		body := `{"region":"east",` + extra + strings.Replace(createPayload[1:], "test-web", name, 1)
		w := request(h, "POST", projectPath+"/environments", token, name, "", body)
		var a store.Accepted
		if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &a) != nil {
			t.Fatalf("create %s: %d %s", name, w.Code, w.Body)
		}
		return a
	}
	register(cfg.AgentID, "east", 23000)
	active := create("active", "")
	task, err := db.LeaseTask(ctx, cfg.AgentID, time.Now().Add(-cfg.NodeOfflineAfter))
	if err != nil || task == nil || task.ID != active.OperationID {
		t.Fatal("expected leased operation", err)
	}
	fixed := create("fixed", fmt.Sprintf(`"nodeId":%q,`, cfg.AgentID))
	copyTarget := create("clone", "")
	exec(`INSERT INTO environment_copies(target_id, source_id, migrate) VALUES($1,$2,false)`, copyTarget.EnvironmentID, active.EnvironmentID)
	expired := create("expired", "")
	exec(`UPDATE resource_reservations SET lease_expires_at=now()-interval '1 minute' WHERE environment_id=$1`, expired.EnvironmentID)
	previous := create("previous", "")
	exec(`UPDATE operations SET attempt_count=1 WHERE id=$1`, previous.OperationID)
	movable := create("movable", "")
	exec(`UPDATE nodes SET last_heartbeat_at=now()-interval '5 minutes' WHERE id=$1`, cfg.AgentID)
	if err := db.MarkNodesOffline(ctx, time.Now().Add(-cfg.NodeOfflineAfter)); err != nil {
		t.Fatal(err)
	}
	register("west-node", "west", 24000)
	type allocation struct {
		id, node string
		port     int
		deadline time.Time
	}
	reserved := func(id string) allocation {
		t.Helper()
		var a allocation
		err := db.Pool.QueryRow(ctx, `SELECT r.id,r.node_id,l.host_port,r.lease_expires_at
			FROM resource_reservations r JOIN fleet_port_leases l USING(environment_id,node_id)
			JOIN environments e ON e.id=r.environment_id AND e.node_id=r.node_id
			WHERE r.state='HELD' AND r.environment_id=$1 AND NOT l.pending_release`, id).Scan(&a.id, &a.node, &a.port, &a.deadline)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	before := reserved(movable.EnvironmentID)
	run := func() error {
		_, err := db.ReassignPendingCreates(ctx, cfg.AgentID, cfg.NodeOfflineAfter, false, "")
		return err
	}
	if err := run(); err != nil || reserved(movable.EnvironmentID) != before {
		t.Fatal("out-of-region assignment did not roll back", err)
	}
	register("east-node", "east", 25000)
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- run() }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	after := reserved(movable.EnvironmentID)
	if before.id == after.id || after.node != "east-node" || after.port != 25000 || !before.deadline.Equal(after.deadline) {
		t.Fatalf("invalid reservation change: %+v -> %+v", before, after)
	}
	for _, skip := range []store.Accepted{fixed, copyTarget, expired, previous} {
		if reserved(skip.EnvironmentID).node != cfg.AgentID {
			t.Fatal("ineligible task moved", skip.EnvironmentID)
		}
	}
	var audits, old, current int
	err = db.Pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM audit_logs WHERE action='REASSIGN_PENDING_CREATE' AND resource_id=$1
			AND before_data->>'nodeId'=$2 AND after_data->>'nodeId'='east-node' AND metadata->>'operationId'=$3),
		(SELECT reserved_environments FROM nodes WHERE id=$2),
		(SELECT reserved_environments FROM nodes WHERE id='east-node')`,
		movable.EnvironmentID, cfg.AgentID, movable.OperationID).Scan(&audits, &old, &current)
	if err != nil || audits != 1 || old != 5 || current != 1 {
		t.Fatalf("audits=%d old=%d current=%d err=%v", audits, old, current, err)
	}
	newTask, err := db.LeaseTask(ctx, "east-node", time.Now().Add(-cfg.NodeOfflineAfter))
	if err != nil || newTask == nil || newTask.ID != movable.OperationID || newTask.Spec.HostPorts["http"] != 25000 {
		t.Fatalf("wrong task on new node: %+v %v", newTask, err)
	}
	if err := db.ReportTask(ctx, cfg.AgentID, task.ID, task.LeaseToken, nil, &model.TaskResult{Success: true, Phase: "RUNNING"}); err != nil {
		t.Fatal("original working lease disrupted", err)
	}

	// A full batch with no available capacity must not prevent the next
	// candidate being visited when another node becomes available.
	exec(`UPDATE projects SET quota_environments=50 WHERE id=$1`, cfg.APIProjectID)
	exec(`UPDATE nodes SET status='DRAINING' WHERE id='east-node'`)
	if err := db.HeartbeatNode(ctx, cfg.AgentID, "READY"); err != nil {
		t.Fatal(err)
	}
	var last store.Accepted
	for i := range 17 {
		a := create(fmt.Sprintf("batch-%02d", i), "")
		if a.OperationID > last.OperationID {
			last = a
		}
	}
	exec(`UPDATE nodes SET status='UNREACHABLE',last_heartbeat_at=now()-interval '5 minutes' WHERE id=$1`, cfg.AgentID)
	cursor, err := db.ReassignPendingCreates(ctx, cfg.AgentID, cfg.NodeOfflineAfter, false, "")
	if err != nil || cursor == "" || cursor >= last.OperationID {
		t.Fatal("did not advance past blocked jobs", cursor, err)
	}
	exec(`UPDATE nodes SET status='READY',last_heartbeat_at=now() WHERE id='east-node'`)
	cursor, err = db.ReassignPendingCreates(ctx, cfg.AgentID, cfg.NodeOfflineAfter, false, cursor)
	if err != nil || cursor != "" || reserved(last.EnvironmentID).node != "east-node" {
		t.Fatal("last eligible job starved", cursor, err)
	}
}
