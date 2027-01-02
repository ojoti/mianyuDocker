package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/config"
	"github.com/ojoti/mianyuDocker/internal/model"
)

type blockingRuntime struct {
	Runtime
	started chan string
	release chan struct{}
}

func (b *blockingRuntime) Stop(ctx context.Context, id string, _ int) error {
	b.started <- "stop:" + id
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.release:
		return nil
	}
}

func (b *blockingRuntime) Start(_ context.Context, id string, _ model.EnvironmentSpec) ([]model.Endpoint, error) {
	b.started <- "start:" + id
	return nil, nil
}

func (b *blockingRuntime) Logs(_ context.Context, id string, _ int, _ time.Time) ([]string, error) {
	b.started <- "logs:" + id
	return []string{"ok"}, nil
}

func TestBoundedWorkersAndLogLane(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	rt := &blockingRuntime{started: make(chan string, 5), release: make(chan struct{})}
	work, logs := make(chan model.AgentTask, 4), make(chan model.AgentTask, 1)
	work <- model.AgentTask{ID: "a", NodeID: "node", EnvironmentID: "one", Action: "STOP"}
	work <- model.AgentTask{ID: "b", NodeID: "node", EnvironmentID: "one", Action: "START"}
	work <- model.AgentTask{ID: "c", NodeID: "node", EnvironmentID: "two", Action: "STOP"}
	work <- model.AgentTask{ID: "d", NodeID: "node", EnvironmentID: "three", Action: "STOP"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/tasks/lease") {
			tasks := work
			if r.URL.Query().Get("lane") == "logs" {
				tasks = logs
			}
			select {
			case task := <-tasks:
				_ = json.NewEncoder(w).Encode(task)
				return
			default:
			}
		}
		w.WriteHeader(204)
	}))
	defer server.Close()
	a := New(config.Agent{ID: "node", ControlPlaneURL: server.URL, PollInterval: 5 * time.Millisecond}, rt, slog.New(slog.NewTextHandler(io.Discard, nil)))
	queue := &dispatch{tails: map[string]chan struct{}{}}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); a.poll(ctx, queue, "work", 3) }()
	go func() { defer wg.Done(); a.poll(ctx, queue, "logs", 1) }()
	defer func() { cancel(); wg.Wait() }()
	await := func(want map[string]bool) {
		t.Helper()
		for len(want) != 0 {
			select {
			case seen := <-rt.started:
				if !want[seen] {
					t.Fatalf("unexpected task %q, expected %v", seen, want)
				}
				delete(want, seen)
			case <-ctx.Done():
				t.Fatalf("missing %v", want)
			}
		}
	}
	await(map[string]bool{"stop:one": true, "stop:two": true})
	logs <- model.AgentTask{ID: "log_read", NodeID: "node", EnvironmentID: "one", Action: "LOGS"}
	await(map[string]bool{"logs:one": true})
	if len(work) != 1 {
		t.Fatal("leased more tasks than available slots")
	}
	close(rt.release)
	await(map[string]bool{"start:one": true, "stop:three": true})
}
