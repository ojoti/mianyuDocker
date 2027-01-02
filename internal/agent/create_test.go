package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ojoti/mianyuDocker/internal/config"
	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/runtime/docker"
)

// Each call starts a new agent. The control plane acknowledges but does not
// persist results, allowing the same operation to be replayed on a new lease.
func executeCreate(t *testing.T, ctx context.Context, rt Runtime, task model.AgentTask) model.TaskResult {
	t.Helper()
	results := make(chan model.TaskResult, 1)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/result") {
			var result model.TaskResult
			if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
				t.Error(err)
			}
			results <- result
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer control.Close()
	a := New(config.Agent{ID: task.NodeID, ControlPlaneURL: control.URL}, rt, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.execute(ctx, task)
	select {
	case result := <-results:
		if result.LeaseToken != task.LeaseToken {
			t.Fatal("wrong lease reported")
		}
		return result
	default:
		t.Fatal("missing task result")
		return model.TaskResult{}
	}
}

type replayRuntime struct {
	Runtime
	started, deleted, removedData bool
}

func (r *replayRuntime) PullImage(context.Context, string, string) error {
	if r.started {
		return errors.New("registry unavailable")
	}
	return nil
}

func (r *replayRuntime) CreateAndStart(context.Context, string, int64, model.EnvironmentSpec) ([]model.Endpoint, error) {
	r.started = true
	return nil, nil
}

func (r *replayRuntime) Delete(context.Context, string) error {
	r.deleted = true
	return nil
}

func (r *replayRuntime) DeleteData(context.Context, string) error {
	r.removedData = true
	return nil
}

func TestCreateReplayWithoutInventory(t *testing.T) {
	rt := &replayRuntime{}
	task := model.AgentTask{Action: "CREATE", ID: "task", EnvironmentID: "env_test", Revision: 1, LeaseToken: "first",
		Spec: model.EnvironmentSpec{ResolvedImage: "example:1", PullPolicy: "ALWAYS", VolumePath: "/work"}}
	if result := executeCreate(t, t.Context(), rt, task); !result.Success || !rt.started {
		t.Fatal("initial creation failed", result)
	}
	task.LeaseToken = "second"
	got := executeCreate(t, t.Context(), rt, task)
	if got.Success || got.Cleaned || got.Error == nil || got.Error.Retryable || rt.deleted || rt.removedData {
		t.Fatalf("replay without inventory must preserve existing resources: result=%+v runtime=%+v", got, rt)
	}
}

func TestCreateReconciliation(t *testing.T) {
	t.Setenv("MIANYU_REGISTRY_CONFIG", "")
	for _, tc := range []struct {
		name                 string
		pull, success, clean bool
	}{
		{"running", false, true, false},
		{"restored", false, true, false},
		{"unhealthy", false, false, false},
		{"foreign", false, false, false},
		{"wrong-revision", false, false, false},
		{"unconfirmed-exit", false, false, false},
		{"inspect-timeout", false, false, false},
		{"start-timeout", false, false, false},
		{"first-pull-failed", true, false, true},
		{"volume-only", true, false, false},
		{"network-only", true, false, false},
		{"previous-only", true, false, false},
		{"inventory-timeout", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := model.AgentTask{Action: "CREATE", ID: "task", EnvironmentID: "env_test", NodeID: "node", Revision: 1, LeaseToken: "new",
				Spec: model.EnvironmentSpec{ResolvedImage: "example:1", PullPolicy: "ALWAYS", VolumePath: "/work"}}
			if tc.name == "restored" {
				task.InitialRestore = &model.ToolRequest{Kind: "RESTORE", EnvironmentID: task.EnvironmentID, NodeID: task.NodeID,
					SourceEnvironmentID: identity.New("env"), BackupID: identity.New("bak"), Digest: strings.Repeat("1", 64)}
			}
			var pulls, starts atomic.Int32
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				const labels = `{"com.mianyu.managed":"true","com.mianyu.environment.id":"env_test","com.mianyu.environment.revision":"1"}`
				path := strings.TrimPrefix(r.URL.Path, "/v1.44")
				if r.Method == "POST" && path == "/images/create" {
					pulls.Add(1)
					http.Error(w, "registry unavailable", 503)
					return
				}
				if tc.name == "start-timeout" && r.Method == "POST" && path == "/containers/target/start" {
					starts.Add(1)
					http.Error(w, "timeout", 504)
					return
				}
				if r.Method != "GET" {
					t.Errorf("unexpected mutation: %s %s", r.Method, path)
					http.Error(w, "unexpected mutation", 500)
					return
				}
				switch path {
				case "/containers/mianyu-env-test/json", "/containers/target/json":
					if tc.name == "inspect-timeout" {
						http.Error(w, "timeout", 504)
						return
					}
					if tc.pull {
						http.NotFound(w, r)
						return
					}
					cur, health := labels, "healthy"
					switch tc.name {
					case "unhealthy":
						health = "unhealthy"
					case "foreign":
						cur = strings.Replace(cur, "env_test", "env_other", 1)
					case "wrong-revision":
						cur = strings.Replace(cur, `"1"`, `"2"`, 1)
					}
					status := "running"
					switch tc.name {
					case "unconfirmed-exit":
						status = "exited"
					case "start-timeout":
						status = "created"
					}
					fmt.Fprintf(w, `{"Id":"target","Config":{"Labels":%s},"State":{"Status":%q,"Running":%t,"Health":{"Status":%q}},
						"Mounts":[{"Name":"mianyu-env-test-data","Type":"volume","Destination":"/work"}]}`, cur, status, status == "running", health)
					return
				case "/volumes/mianyu-env-test-data":
					if tc.name == "inventory-timeout" {
						http.Error(w, "timeout", 504)
						return
					}
					if !tc.pull || tc.name == "volume-only" {
						fmt.Fprintf(w, `{"Name":"mianyu-env-test-data","Driver":"local","Labels":%s}`, labels)
						return
					}
				case "/networks/mianyu-env-test":
					if tc.name == "network-only" {
						fmt.Fprintf(w, `{"Id":"network","Labels":%s}`, labels)
						return
					}
				case "/containers/mianyu-env-test-previous/json":
					if tc.name == "previous-only" {
						fmt.Fprintf(w, `{"Id":"old","Config":{"Labels":%s}}`, labels)
						return
					}
				default:
					t.Error("unexpected Docker read", path)
				}
				http.NotFound(w, r)
			}))
			defer engine.Close()
			client, err := docker.New(engine.URL, "localhost", false)
			if err != nil {
				t.Fatal(err)
			}
			got := executeCreate(t, t.Context(), client, task)
			if pulls.Load() > 1 || (pulls.Load() == 1) != tc.pull || (tc.name == "start-timeout" && starts.Load() != 1) ||
				got.Success != tc.success || got.Cleaned != tc.clean ||
				(!got.Success && (got.Error == nil || got.Error.Retryable != tc.clean)) {
				t.Fatalf("pulls=%d starts=%d result=%+v error=%+v", pulls.Load(), starts.Load(), got, got.Error)
			}
		})
	}
}
