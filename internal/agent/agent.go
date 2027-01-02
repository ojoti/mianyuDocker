package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ojoti/mianyuDocker/internal/config"
	"github.com/ojoti/mianyuDocker/internal/model"
	dockerruntime "github.com/ojoti/mianyuDocker/internal/runtime/docker"
)

type Runtime interface {
	Ping(context.Context) error
	Version(context.Context) (dockerruntime.Version, error)
	PullImage(context.Context, string, string) error
	Logs(context.Context, string, int, time.Time) ([]string, error)
	CreateAndStart(context.Context, string, int64, model.EnvironmentSpec) ([]model.Endpoint, error)
	Rebuild(context.Context, model.AgentTask) ([]model.Endpoint, bool, error)
	Update(context.Context, string, model.EnvironmentSpec) ([]model.Endpoint, string, error)
	Start(context.Context, string, model.EnvironmentSpec) ([]model.Endpoint, error)
	Stop(context.Context, string, int) error
	Restart(context.Context, string, int, model.EnvironmentSpec) ([]model.Endpoint, error)
	Delete(context.Context, string) error
	DeleteData(context.Context, string) error
	RunTool(context.Context, model.AgentTask) (*model.ToolResult, error)
}

// A runtime without inventory support must never claim a failed CREATE is clean.
type createReconciler interface {
	ResumeCreate(context.Context, model.AgentTask) ([]model.Endpoint, bool, error)
	CreateResourcesAbsent(context.Context, model.AgentTask) bool
}

type Agent struct {
	config     config.Agent
	runtime    Runtime
	httpClient *http.Client
	logger     *slog.Logger
}

func New(cfg config.Agent, runtime Runtime, logger *slog.Logger) *Agent {
	return &Agent{
		config:     cfg,
		runtime:    runtime,
		httpClient: &http.Client{Timeout: 30 * time.Second},
		logger:     logger,
	}
}

func (a *Agent) Run(ctx context.Context) error {
	if err := a.waitForDocker(ctx); err != nil {
		return err
	}
	if err := a.registerUntilReady(ctx); err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go a.keepAlive(ctx)
	go a.sampleFleet(ctx)
	go a.reconcileResources(ctx)
	n := a.config.Workers
	if n <= 0 {
		n = 4
	}
	var wg sync.WaitGroup
	queue := &dispatch{tails: make(map[string]chan struct{})}
	wg.Add(2)
	go func() { defer wg.Done(); a.poll(ctx, queue, "work", min(n, 32)) }()
	go func() { defer wg.Done(); a.poll(ctx, queue, "logs", 1) }()
	wg.Wait()
	return ctx.Err()
}

func (a *Agent) keepAlive(ctx context.Context) {
	ticker := time.NewTicker(a.config.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := a.runtime.Ping(check)
			if err == nil {
				err = a.heartbeat(check)
			}
			cancel()
			if err != nil {
				a.logger.Warn("heartbeat unavailable", "error", err)
			}
		}
	}
}

func (a *Agent) waitForDocker(ctx context.Context) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		if err := a.runtime.Ping(ctx); err == nil {
			return nil
		} else {
			a.logger.Warn("waiting for Docker Engine", "error", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (a *Agent) registerUntilReady(ctx context.Context) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		if err := a.register(ctx); err == nil {
			a.logger.Info("node registered", "nodeId", a.config.ID)
			return nil
		} else {
			a.logger.Warn("waiting for control plane", "error", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (a *Agent) register(ctx context.Context) error {
	version, err := a.runtime.Version(ctx)
	if err != nil {
		return err
	}
	registration := model.NodeRegistration{
		ID:               a.config.ID,
		Name:             a.config.Name,
		AdvertiseAddress: a.config.AdvertiseAddress,
		Capacity: model.NodeCapacity{
			CPUMilli:         a.config.CPUCapacityMilli,
			MemoryMiB:        a.config.MemoryCapacityMiB,
			EphemeralDiskGiB: a.config.DiskCapacityGiB,
		},
		Capabilities:  model.NodeCapabilities{RestoreOnCreate: true, DiskQuota: a.config.DiskQuotaSupported, Bandwidth: a.config.BandwidthSupported, VolumeQuota: a.config.QuotaVolumeDriver != ""},
		DockerVersion: version.Version,
	}
	return a.request(ctx, http.MethodPost, "/internal/v1/agents/register", registration, nil, nil)
}

func (a *Agent) heartbeat(ctx context.Context) error {
	path := "/internal/v1/agents/" + url.PathEscape(a.config.ID) + "/heartbeat"
	return a.request(ctx, http.MethodPost, path, map[string]string{"status": "ONLINE"}, nil, nil)
}

func (a *Agent) leaseTask(ctx context.Context, lane string) (*model.AgentTask, error) {
	path := "/internal/v1/agents/" + url.PathEscape(a.config.ID) + "/tasks/lease?lane=" + lane
	var task model.AgentTask
	status, err := a.requestStatus(ctx, http.MethodPost, path, nil, &task)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent {
		return nil, nil
	}
	return &task, nil
}

func (a *Agent) execute(ctx context.Context, task model.AgentTask) {
	parent := ctx
	timeout := 8 * time.Minute
	if task.Action == "LOGS" {
		timeout = 9 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	a.logger.Info("executing task", "taskId", task.ID, "operationId", task.OperationID, "action", task.Action)
	result := model.TaskResult{LeaseToken: task.LeaseToken}
	var err error

	switch task.Action {
	case "LOGS":
		result.Logs, err = a.runtime.Logs(ctx, task.EnvironmentID, task.LogLimit, task.LogSince)
	case "TOOL":
		if task.Tool != nil && task.Tool.Kind == "PTY" {
			result.Tool, err = a.runPTY(ctx, task)
			break
		}
		result.Tool, err = a.runtime.RunTool(ctx, task)
	case "REINSTALL", "PORTS":
		result.Endpoints, result.RolledBack, err = a.runtime.Rebuild(ctx, task)
		result.Phase = task.DesiredState
	case "CREATE":
		result.Phase = model.PhaseRunning
		reconciler, canInspect := a.runtime.(createReconciler)
		if canInspect {
			var resumed bool
			result.Endpoints, resumed, err = reconciler.ResumeCreate(ctx, task)
			if err != nil || resumed {
				break
			}
		}
		a.progress(ctx, task, model.PhasePullingImage, 30, "pulling image")
		err = a.runtime.PullImage(ctx, task.Spec.ResolvedImage, task.Spec.PullPolicy)
		if err != nil {
			err = fmt.Errorf("pull image: %w", err)
			result.Cleaned = canInspect && reconciler.CreateResourcesAbsent(ctx, task)
			break
		}
		a.progress(ctx, task, model.PhaseProvisioning, 60, "creating container")
		if task.InitialRestore != nil {
			if restore, ok := a.runtime.(interface {
				RestoreAndStart(context.Context, model.AgentTask) ([]model.Endpoint, error)
			}); ok {
				result.Endpoints, err = restore.RestoreAndStart(ctx, task)
			} else {
				err = errors.New("runtime cannot restore on create")
			}
		} else {
			result.Endpoints, err = a.runtime.CreateAndStart(ctx, task.EnvironmentID, task.Revision, task.Spec)
		}
	case "UPDATE":
		a.progress(ctx, task, model.PhaseUpdating, 50, "updating container limits")
		result.Endpoints, result.Phase, err = a.runtime.Update(ctx, task.EnvironmentID, task.Spec)
	case "START":
		a.progress(ctx, task, model.PhaseProvisioning, 50, "starting container")
		result.Endpoints, err = a.runtime.Start(ctx, task.EnvironmentID, task.Spec)
		result.Phase = model.PhaseRunning
	case "STOP":
		a.progress(ctx, task, model.PhaseStopping, 50, "stopping container")
		err = a.runtime.Stop(ctx, task.EnvironmentID, task.Spec.Lifecycle.StopGracePeriodSeconds)
		result.Phase = model.PhaseStopped
	case "RESTART":
		a.progress(ctx, task, model.PhaseStopping, 40, "restarting container")
		result.Endpoints, err = a.runtime.Restart(ctx, task.EnvironmentID, task.Spec.Lifecycle.StopGracePeriodSeconds, task.Spec)
		result.Phase = model.PhaseRunning
	case "DELETE":
		a.progress(ctx, task, model.PhaseDeleting, 50, "removing container and network")
		err = a.runtime.Delete(ctx, task.EnvironmentID)
		if err == nil && task.Spec.VolumePath != "" {
			err = a.runtime.DeleteData(ctx, task.EnvironmentID)
		}
		result.Phase = model.PhaseDeleted
	default:
		err = fmt.Errorf("unsupported action %q", task.Action)
	}

	result.Success = err == nil
	ctx = parent
	if err != nil {
		result.Phase = model.PhaseFailed
		result.Error = classifyError(task.Action, err)
		if result.RolledBack {
			result.Phase = task.DesiredState
			result.Error = &model.OperationError{Code: "REBUILD_ROLLED_BACK", Message: "rebuild failed; previous service restored"}
		}
		// Even a timed-out start may have already accepted application writes.
		if task.Action == "CREATE" && !result.Cleaned {
			result.Error.Retryable = false
			result.Error.Message = "creation not confirmed; inspect node resources before explicit deletion"
		}
		// Docker errors can contain registry and application details; do not log request bodies.
		a.logger.Error("task failed", "taskId", task.ID, "code", result.Error.Code)
	}
	if reportErr := a.reportResult(ctx, task, result); reportErr != nil {
		if task.Action == "LOGS" {
			return
		}
		a.logger.Error("task result report failed", "taskId", task.ID, "error", reportErr)
		for attempt := 1; attempt <= 5 && reportErr != nil; attempt++ {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(attempt) * time.Second):
				reportErr = a.reportResult(ctx, task, result)
			}
		}
	}
}

func classifyError(action string, err error) *model.OperationError {
	code := "RUNTIME_ERROR"
	retryable := true
	switch {
	case errors.Is(err, dockerruntime.ErrTerminalDisabled):
		code = "TERMINAL_DISABLED"
		retryable = false
	case errors.Is(err, dockerruntime.ErrDiskQuotaUnsupported), errors.Is(err, dockerruntime.ErrPolicyUnsupported):
		code = "CAPABILITY_UNSUPPORTED"
		retryable = false
	case strings.Contains(strings.ToLower(err.Error()), "pull"):
		code = "IMAGE_PULL_FAILED"
	case action == "CREATE":
		code = "CONTAINER_CREATE_FAILED"
	case action == "START" || action == "RESTART":
		code = "CONTAINER_START_FAILED"
	case action == "DELETE":
		code = "CLEANUP_FAILED"
	}
	return &model.OperationError{Code: code, Message: "node could not complete " + action, Retryable: retryable}
}

func (a *Agent) progress(ctx context.Context, task model.AgentTask, phase string, progress int, message string) {
	path := "/internal/v1/agents/" + url.PathEscape(a.config.ID) + "/tasks/" + url.PathEscape(task.ID) + "/progress"
	payload := model.TaskProgress{LeaseToken: task.LeaseToken, Phase: phase, Progress: progress, Message: message}
	if err := a.request(ctx, http.MethodPost, path, payload, nil, nil); err != nil {
		a.logger.Warn("task progress report failed", "taskId", task.ID, "error", err)
	}
}

func (a *Agent) reportResult(ctx context.Context, task model.AgentTask, result model.TaskResult) error {
	path := "/internal/v1/agents/" + url.PathEscape(a.config.ID) + "/tasks/" + url.PathEscape(task.ID) + "/result"
	return a.request(ctx, http.MethodPost, path, result, nil, nil)
}

func (a *Agent) request(ctx context.Context, method, path string, body any, response any, extra map[string]string) error {
	_, err := a.requestWithHeaders(ctx, method, path, body, response, extra)
	return err
}

func (a *Agent) requestStatus(ctx context.Context, method, path string, body any, response any) (int, error) {
	return a.requestWithHeaders(ctx, method, path, body, response, nil)
}

func (a *Agent) requestWithHeaders(ctx context.Context, method, path string, requestBody any, responseBody any, extra map[string]string) (int, error) {
	var body io.Reader
	if requestBody != nil {
		data, err := json.Marshal(requestBody)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, a.config.ControlPlaneURL+path, body)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "Bearer "+a.config.AgentToken)
	if requestBody != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, value := range extra {
		request.Header.Set(name, value)
	}
	response, err := a.httpClient.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		return response.StatusCode, fmt.Errorf("control plane returned %s: %s", response.Status, strings.TrimSpace(string(data)))
	}
	if responseBody != nil && response.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(responseBody); err != nil {
			return response.StatusCode, err
		}
	}
	return response.StatusCode, nil
}
