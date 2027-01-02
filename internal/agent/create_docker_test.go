package agent

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/identity"
	"github.com/ojoti/mianyuDocker/internal/model"
	"github.com/ojoti/mianyuDocker/internal/runtime/docker"
)

type offlineRegistry struct {
	*docker.Client
	pulls int
}

func (r *offlineRegistry) PullImage(context.Context, string, string) error {
	r.pulls++
	return errors.New("registry offline")
}

func TestDockerCreateReplay(t *testing.T) {
	if os.Getenv("MIANYU_TEST_DOCKER") != "1" {
		t.Skip("set MIANYU_TEST_DOCKER=1 on a dedicated Linux Docker host")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	client, err := docker.New("unix:///var/run/docker.sock", "localhost", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Version(ctx); err != nil {
		t.Fatal(err)
	}
	id := identity.New("env")
	task := model.AgentTask{Action: "CREATE", ID: identity.New("op"), NodeID: "node", EnvironmentID: id, Revision: 1,
		LeaseToken: "first", Spec: model.EnvironmentSpec{
			ResolvedImage: "alpine:3.22", PullPolicy: "IF_NOT_PRESENT", RunAs: "101:101", ReadOnlyRootFilesystem: true,
			VolumePath: "/var", Command: []string{"sh", "-ec", "printf x >> /var/tmp/lease-marker; exec sleep 120"},
		}}
	task.Spec.Resources.Limits = model.ResourceValues{CPUMilli: 500, MemoryMiB: 64, PIDs: 64}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if err := client.Delete(cleanup, id); err != nil {
			t.Error(err)
			return
		}
		if err := client.DeleteData(cleanup, id); err != nil {
			t.Error(err)
		}
	})
	if got := executeCreate(t, ctx, client, task); !got.Success {
		t.Fatalf("initial deployment: %+v", got.Error)
	}
	checkMarker := func() {
		t.Helper()
		read := task
		read.Tool = &model.ToolRequest{Kind: "READ", NodeID: task.NodeID, EnvironmentID: id, Path: "tmp/lease-marker"}
		result, err := client.RunTool(ctx, read)
		if err != nil || string(result.Data) != "x" {
			t.Fatalf("expected exactly one application start and an intact volume: result=%+v err=%v", result, err)
		}
	}
	checkMarker()
	rt := &offlineRegistry{Client: client}
	task.LeaseToken, task.Spec.PullPolicy = "replay", "ALWAYS"
	if got := executeCreate(t, ctx, rt, task); !got.Success || rt.pulls != 0 {
		t.Fatalf("replay contacted registry or failed: pulls=%d error=%+v", rt.pulls, got.Error)
	}
	// Force a failed post-start limit check without modifying the workload.
	task.LeaseToken = "failed-verification"
	task.Spec.Resources.Limits.CPUMilli++
	if got := executeCreate(t, ctx, rt, task); got.Success || got.Cleaned || got.Error == nil || got.Error.Retryable || rt.pulls != 0 {
		t.Fatalf("unexpected replay result: pulls=%d result=%+v", rt.pulls, got)
	}
	checkMarker()
}
