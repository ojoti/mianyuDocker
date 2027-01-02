package api

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/agent"
	"github.com/ojoti/mianyuDocker/internal/auth"
	"github.com/ojoti/mianyuDocker/internal/config"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/runtime/docker"
	"github.com/ojoti/mianyuDocker/internal/store"
)

// The Docker HTTP boundary is the only simulated component in this test.
type engineStub struct {
	mu                                     sync.Mutex
	t                                      *testing.T
	network, container, running, unhealthy bool
	networkLabels, labels                  map[string]string
	config                                 map[string]any
	pulls, restarts, removals              int
}

func (d *engineStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	encode := func(v any) {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			d.t.Error(err)
		}
	}
	if r.URL.Path == "/_ping" {
		fmt.Fprint(w, "OK")
		return
	}
	if r.URL.Path == "/version" {
		encode(docker.Version{Version: "27.0", APIVersion: "1.46"})
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/v1.44")
	if !ok {
		d.t.Errorf("unexpected API path %s", r.URL.Path)
		http.NotFound(w, r)
		return
	}
	switch {
	case path == "/images/nginxinc/nginx-unprivileged:alpine/json":
		http.NotFound(w, r)
	case path == "/images/create":
		if r.URL.Query().Get("fromImage") != "nginxinc/nginx-unprivileged" || r.URL.Query().Get("tag") != "alpine" {
			d.t.Error("wrong image")
		}
		d.pulls++
		encode(map[string]string{"status": "downloaded"})
	case path == "/networks/create":
		var req struct{ Labels map[string]string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			d.t.Error(err)
		}
		d.networkLabels = req.Labels
		d.network = true
		encode(map[string]string{"Id": "network-id"})
	case strings.HasPrefix(path, "/networks/") && r.Method == "GET":
		if !d.network {
			http.NotFound(w, r)
			return
		}
		encode(map[string]any{"Id": "network-id", "Labels": d.networkLabels})
	case path == "/containers/create":
		var req struct {
			Labels      map[string]string
			User        string
			HostConfig  map[string]any
			Healthcheck struct{ Test []string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			d.t.Error(err)
		}
		if !d.network || req.User != "101:101" || req.HostConfig["ReadonlyRootfs"] != true || req.HostConfig["NanoCpus"] != float64(500_000_000) || req.HostConfig["Memory"] != float64(512<<20) || req.HostConfig["PidsLimit"] != float64(256) || !strings.Contains(strings.Join(req.Healthcheck.Test, " "), "http://127.0.0.1:8080/") {
			d.t.Errorf("bad create request %+v", req)
		}
		d.labels, d.config, d.container = req.Labels, req.HostConfig, true
		encode(map[string]string{"Id": "container-id"})
	case strings.HasSuffix(path, "/json") && strings.HasPrefix(path, "/containers/"):
		if !d.container {
			http.NotFound(w, r)
			return
		}
		health := "healthy"
		if d.unhealthy {
			health = "unhealthy"
		}
		encode(map[string]any{
			"Id": "container-id", "HostConfig": d.config, "Config": map[string]any{"Labels": d.labels},
			"State":           map[string]any{"Running": d.running, "Health": map[string]string{"Status": health}},
			"NetworkSettings": map[string]any{"Ports": map[string]any{"8080/tcp": []map[string]string{{"HostIp": "127.0.0.1", "HostPort": "31415"}}}},
		})
	case path == "/containers/container-id/start":
		d.running = true
		w.WriteHeader(204)
	case path == "/containers/container-id/stop":
		if r.URL.Query().Get("t") != "7" {
			d.t.Error("stop grace not applied")
		}
		d.running = false
		w.WriteHeader(204)
	case path == "/containers/container-id/restart":
		d.restarts++
		w.WriteHeader(204)
	case path == "/containers/container-id/update":
		if err := json.NewDecoder(r.Body).Decode(&d.config); err != nil {
			d.t.Error(err)
		}
		if d.config["NanoCpus"] != float64(1_000_000_000) {
			d.t.Error("resize not sent")
		}
		encode(map[string]any{})
	case path == "/containers/container-id/logs":
		if r.URL.Query().Get("tail") != "2" {
			d.t.Error("tail not passed")
		}
		for _, line := range []string{"ready\n", "token=example\n"} {
			header := []byte{1, 0, 0, 0, 0, 0, 0, 0}
			binary.BigEndian.PutUint32(header[4:], uint32(len(line)))
			w.Write(append(header, line...))
		}
	case path == "/containers/container-id" && r.Method == "DELETE":
		d.running, d.container = false, false
		d.removals++
		w.WriteHeader(204)
	case path == "/networks/network-id" && r.Method == "DELETE":
		if d.container {
			d.t.Error("network removed before container")
		}
		d.network = false
		w.WriteHeader(204)
	default:
		d.t.Errorf("unexpected Docker request %s %s", r.Method, path)
		http.NotFound(w, r)
	}
}

func TestAgentWithDockerAPI(t *testing.T) {
	db := testDatabase(t)
	cfg := testConfig()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := NewServer(cfg, db, auth.NewTokenService(cfg.JWTSecret), logger).routes()
	control := httptest.NewServer(h)
	defer control.Close()
	engine := &engineStub{t: t}
	daemon := httptest.NewServer(engine)
	defer daemon.Close()
	client, err := docker.New(daemon.URL, "localhost", false)
	if err != nil {
		t.Fatal(err)
	}
	worker := agent.New(config.Agent{ID: cfg.AgentID, Name: "test", AgentToken: cfg.AgentToken, ControlPlaneURL: control.URL,
		CPUCapacityMilli: 2000, MemoryCapacityMiB: 2048, PollInterval: 20 * time.Millisecond, HeartbeatInterval: 50 * time.Millisecond}, client, logger)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() { cancel(); <-done }()
	token := tokenFor(t, h, cfg)
	wait := func(check func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !check() {
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for agent")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	wait(func() bool { return request(h, "GET", "/readyz", "", "", "", "").Code == 200 })
	call := func(method, path, key, etag, body string, out any) {
		t.Helper()
		w := request(h, method, path, token, key, etag, body)
		if w.Code/100 != 2 {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	run := func(method, path, key, etag, body, status string) string {
		t.Helper()
		var a store.Accepted
		call(method, path, key, etag, body, &a)
		wait(func() bool {
			var op model.Operation
			call("GET", "/api/v1/operations/"+a.OperationID, "", "", "", &op)
			if op.Status == "RUNNING" || op.Status == "QUEUED" {
				return false
			}
			if op.Status != status {
				t.Fatalf("%s: got %s, error %+v", key, op.Status, op.Error)
			}
			return true
		})
		return "/api/v1/environments/" + a.EnvironmentID
	}
	path := run("POST", projectPath+"/environments", "create", "", createPayload, "SUCCEEDED")
	var env model.Environment
	call("GET", path, "", "", "", &env)
	if len(env.Status.Endpoints) != 1 || env.Status.Endpoints[0].URL != "http://127.0.0.1:31415" {
		t.Fatalf("wrong endpoint: %+v", env.Status)
	}
	var logs struct{ Items []string }
	call("GET", path+"/logs?limit=2", "", "", "", &logs)
	if strings.Join(logs.Items, ",") != "ready,[redacted]" {
		t.Fatal("logs not decoded or redacted")
	}
	run("PATCH", path, "resize", `"revision-1"`, `{"resources":{"requests":{"cpuMilli":1000},"limits":{"cpuMilli":1000}}}`, "SUCCEEDED")
	run("POST", path+"/actions/stop", "stop", "", `{"gracePeriodSeconds":7}`, "SUCCEEDED")
	run("POST", path+"/actions/start", "start", "", "", "SUCCEEDED")
	run("POST", path+"/actions/restart", "restart", "", "", "SUCCEEDED")
	run("DELETE", path, "delete", "", "", "SUCCEEDED")
	engine.mu.Lock()
	engine.unhealthy = true
	engine.mu.Unlock()
	failedPath := run("POST", projectPath+"/environments", "unhealthy", "", createPayload, "FAILED")
	var quota model.QuotaResponse
	call("GET", projectPath+"/quota", "", "", "", &quota)
	engine.mu.Lock()
	if !engine.container || !engine.running || !engine.network || engine.removals != 1 || quota.Reserved.CPUMilli != 500 {
		t.Errorf("started workload or reservation discarded after failed health check: removed=%d, quota=%+v", engine.removals, quota.Reserved)
	}
	engine.mu.Unlock()
	run("DELETE", failedPath, "delete-unhealthy", "", "", "SUCCEEDED")
	quota = model.QuotaResponse{}
	call("GET", projectPath+"/quota", "", "", "", &quota)
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if engine.container || engine.network || engine.pulls != 2 || engine.removals != 2 || engine.restarts != 1 || quota.Reserved != (model.Quota{}) {
		t.Errorf("incomplete lifecycle: containers removed=%d, quota=%+v", engine.removals, quota.Reserved)
	}
}
