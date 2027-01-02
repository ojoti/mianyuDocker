package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ojoti/mianyuDocker/internal/model"
)

var ErrDiskQuotaUnsupported = errors.New("ephemeral disk quota is not supported by this node")

type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("docker API returned %d: %s", e.StatusCode, e.Message)
}

type Client struct {
	httpClient       *http.Client
	baseURL          string
	apiMinor         atomic.Int32
	advertiseAddress string
	diskQuota        bool
	quotaDriver      string
	tcPath           string
	archiveDir       string
	transfer         func(context.Context, model.ToolRequest, string, string, io.Writer) error
}

type Version struct {
	Version    string `json:"Version"`
	APIVersion string `json:"ApiVersion"`
}

type containerInspect struct {
	ID         string                                     `json:"Id"`
	Name       string                                     `json:"Name"`
	Mounts     []struct{ Type, Name, Destination string } `json:"Mounts"`
	HostConfig struct {
		Privileged  bool   `json:"Privileged"`
		NetworkMode string `json:"NetworkMode"`
		NanoCPUs    int64  `json:"NanoCpus"`
		Memory      int64  `json:"Memory"`
		PIDs        int64  `json:"PidsLimit"`
	} `json:"HostConfig"`
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	State struct {
		Running   bool      `json:"Running"`
		Status    string    `json:"Status"`
		StartedAt time.Time `json:"StartedAt"`
		ExitCode  int       `json:"ExitCode"`
		Health    *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
	NetworkSettings struct {
		Ports map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"Ports"`
	} `json:"NetworkSettings"`
}

func New(host, advertiseAddress string, diskQuota bool) (*Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	baseURL := strings.TrimRight(host, "/")

	switch {
	case strings.HasPrefix(host, "unix://"):
		socket := strings.TrimPrefix(host, "unix://")
		if socket == "" {
			return nil, errors.New("DOCKER_HOST unix socket path is empty")
		}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}
		baseURL = "http://docker"
	case strings.HasPrefix(host, "tcp://"):
		baseURL = "http://" + strings.TrimPrefix(host, "tcp://")
	case strings.HasPrefix(host, "http://"), strings.HasPrefix(host, "https://"):
	default:
		return nil, fmt.Errorf("unsupported DOCKER_HOST %q", host)
	}

	return &Client{
		httpClient:       &http.Client{Transport: transport, Timeout: 6 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		baseURL:          baseURL,
		advertiseAddress: advertiseAddress,
		diskQuota:        diskQuota,
		archiveDir:       backupDirectory,
		transfer:         transferS3,
	}, nil
}

func (c *Client) Ping(ctx context.Context) error {
	response, err := c.do(ctx, http.MethodGet, "/_ping", nil, nil)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(response.Body, 32))
	if strings.TrimSpace(string(data)) != "OK" {
		return fmt.Errorf("unexpected Docker ping response %q", data)
	}
	return nil
}

func (c *Client) Version(ctx context.Context) (Version, error) {
	var version Version
	if err := c.doJSON(ctx, http.MethodGet, "/version", nil, &version); err != nil {
		return Version{}, err
	}
	minor, err := strconv.Atoi(strings.TrimPrefix(version.APIVersion, "1."))
	if err != nil || !strings.HasPrefix(version.APIVersion, "1.") || minor < 43 {
		return Version{}, fmt.Errorf("Docker API 1.43 or newer required; daemon reports %q", version.APIVersion)
	}
	c.apiMinor.Store(int32(min(minor, 44)))
	if err := c.checkDriver(ctx); err != nil {
		return Version{}, err
	}
	return version, nil
}

func (c *Client) PullImage(ctx context.Context, image, policy string) error {
	if !model.ToolImageValid(image) {
		return errors.New("invalid image reference")
	}
	if policy == "IF_NOT_PRESENT" {
		if err := c.doJSON(ctx, "GET", "/images/"+image+"/json", nil, nil); err == nil {
			return nil
		} else if !isNotFound(err) {
			return err
		}
	}
	repo, tag, hasDigest := strings.Cut(image, "@")
	if !hasDigest {
		tag = "latest"
		if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
			repo, tag = repo[:i], repo[i+1:]
		}
	}
	path := "/images/create?" + url.Values{"fromImage": {repo}, "tag": {tag}}.Encode()
	headers, err := registryHeaders(image)
	if err != nil {
		return err
	}
	response, err := c.do(ctx, http.MethodPost, path, nil, headers)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	scanner := bufio.NewScanner(response.Body)
	buffer := make([]byte, 64*1024)
	scanner.Buffer(buffer, 1024*1024)
	for scanner.Scan() {
		var event struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &event); err == nil && event.Error != "" {
			return errors.New(event.Error)
		}
	}
	return scanner.Err()
}

func (c *Client) CreateAndStart(ctx context.Context, environmentID string, revision int64, spec model.EnvironmentSpec) ([]model.Endpoint, error) {
	return c.createContainer(ctx, environmentID, revision, spec, nil)
}

func (c *Client) RestoreAndStart(ctx context.Context, t model.AgentTask) ([]model.Endpoint, error) {
	if err := validateInitialRestore(t); err != nil {
		return nil, err
	}
	return c.createContainer(ctx, t.EnvironmentID, t.Revision, t.Spec, t.InitialRestore)
}

func validateInitialRestore(t model.AgentTask) error {
	q := t.InitialRestore
	if q == nil || q.Kind != "RESTORE" || q.EnvironmentID != t.EnvironmentID || q.NodeID != t.NodeID || q.Validate() != nil ||
		!localID(q.SourceEnvironmentID) || !localID(q.EnvironmentID) || q.SourceEnvironmentID == q.EnvironmentID || !volumePathValid(t.Spec.VolumePath) {
		return errors.New("invalid initial restore")
	}
	return nil
}

// ResumeCreate reconciles a lost response before contacting the image registry.
// A missing container is not proof that its persistent volume is empty.
func (c *Client) ResumeCreate(ctx context.Context, t model.AgentTask) ([]model.Endpoint, bool, error) {
	if t.InitialRestore != nil {
		if err := validateInitialRestore(t); err != nil {
			return nil, false, err
		}
	}
	if err := c.checkCapabilities(t.Spec); err != nil {
		return nil, false, err
	}
	return c.resumeContainer(ctx, t.EnvironmentID, t.Revision, t.Spec, t.InitialRestore)
}

// CreateResourcesAbsent is only used before any provisioning request has been
// issued. Never infer absence from a canceled or ambiguous Docker write.
func (c *Client) CreateResourcesAbsent(ctx context.Context, t model.AgentTask) bool {
	id := t.EnvironmentID
	if _, err := c.managed(ctx, id); !isNotFound(err) {
		return false
	}
	if _, err := c.previous(ctx, id); !isNotFound(err) {
		return false
	}
	if _, err := c.network(ctx, resourceName(id), id); !isNotFound(err) {
		return false
	}
	return t.Spec.VolumePath == "" || isNotFound(c.checkDataVolume(ctx, id))
}

func (c *Client) resumeContainer(ctx context.Context, id string, revision int64, spec model.EnvironmentSpec, restore *model.ToolRequest) ([]model.Endpoint, bool, error) {
	current, err := c.managed(ctx, id)
	if isNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if current.Config.Labels[revisionLabel] != strconv.FormatInt(revision, 10) {
		return nil, true, errors.New("container revision conflict")
	}
	if err := c.checkWorkspace(ctx, current, id, spec.VolumePath, spec.VolumeGiB); err != nil {
		return nil, true, err
	}
	if !current.State.Running {
		switch {
		case current.State.Status == "created" && current.State.StartedAt.IsZero():
			if restore != nil {
				if err := c.populate(ctx, current.ID, spec, *restore); err != nil {
					return nil, true, err
				}
			}
		case current.State.Status == "exited" && !current.State.StartedAt.IsZero():
			// The application may have written data. Never reapply its archive.
		default:
			return nil, true, errors.New("cannot confirm previous container start")
		}
		if err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(current.ID)+"/start", nil, nil); err != nil {
			return nil, true, err
		}
	}
	endpoints, err := c.readyEndpoints(ctx, id, current.ID, spec)
	return endpoints, true, err
}

func (c *Client) createContainer(ctx context.Context, environmentID string, revision int64, spec model.EnvironmentSpec, restore *model.ToolRequest) ([]model.Endpoint, error) {
	if err := c.checkCapabilities(spec); err != nil {
		return nil, err
	}
	if endpoints, found, err := c.resumeContainer(ctx, environmentID, revision, spec, restore); found || err != nil {
		return endpoints, err
	}

	name := resourceName(environmentID)
	if err := c.ensureNetwork(ctx, name, environmentID); err != nil {
		return nil, err
	}
	request, err := buildCreateRequest(environmentID, revision, name, spec, c.diskQuota)
	if err != nil {
		return nil, err
	}
	if spec.VolumePath != "" {
		if err := c.prepareDataVolume(ctx, environmentID, spec.VolumeGiB, restore != nil); err != nil {
			return nil, err
		}
		if spec.VolumeGiB > 0 {
			request["HostConfig"].(map[string]any)["VolumeDriver"] = c.quotaDriver
		}
	}
	if err := configureDatabase(request, spec, environmentID); err != nil {
		return nil, err
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(name), request, &created); err != nil {
		return nil, fmt.Errorf("create container: %w", err)
	}
	if created.ID == "" {
		return nil, errors.New("Docker did not return a container ID")
	}
	if restore != nil {
		if err := c.populate(ctx, created.ID, spec, *restore); err != nil {
			return nil, err
		}
	}
	if err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(created.ID)+"/start", nil, nil); err != nil {
		return nil, fmt.Errorf("start container: %w", err)
	}
	return c.readyEndpoints(ctx, environmentID, created.ID, spec)
}

func (c *Client) populate(ctx context.Context, id string, spec model.EnvironmentSpec, q model.ToolRequest) error {
	user, err := runAs(spec)
	if err != nil {
		return err
	}
	cur, err := c.inspect(ctx, id)
	if err != nil {
		return err
	}
	if cur.ID != id || !owns(cur.Config.Labels, q.EnvironmentID) || cur.State.Running || cur.State.Status != "created" || !cur.State.StartedAt.IsZero() {
		return errors.New("initial restore requires an unstarted managed container")
	}
	if err := c.checkWorkspace(ctx, cur, q.EnvironmentID, spec.VolumePath, spec.VolumeGiB); err != nil {
		return err
	}
	_, err = c.backup(ctx, id, spec.VolumePath, user, q)
	return err
}

func verifyLimits(current containerInspect, spec model.EnvironmentSpec) error {
	actual, expected := current.HostConfig, spec.Resources.Limits
	if actual.NanoCPUs != expected.CPUMilli*1_000_000 || actual.Memory != expected.MemoryMiB*1024*1024 || actual.PIDs != expected.PIDs {
		return errors.New("Docker reported different CPU, memory or PID limits")
	}
	return nil
}

func (c *Client) Update(ctx context.Context, environmentID string, spec model.EnvironmentSpec) ([]model.Endpoint, string, error) {
	if spec.Resources.Limits.EphemeralDiskGiB > 0 && !c.diskQuota {
		return nil, "", ErrDiskQuotaUnsupported
	}
	managed, err := c.managed(ctx, environmentID)
	if err != nil {
		return nil, "", err
	}
	name := managed.ID
	request := map[string]any{
		"NanoCpus":   spec.Resources.Limits.CPUMilli * 1_000_000,
		"Memory":     spec.Resources.Limits.MemoryMiB * 1024 * 1024,
		"MemorySwap": spec.Resources.Limits.MemoryMiB * 1024 * 1024,
		"PidsLimit":  spec.Resources.Limits.PIDs,
	}
	if err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(name)+"/update", request, nil); err != nil {
		return nil, "", err
	}
	current, err := c.inspect(ctx, name)
	if err != nil {
		return nil, "", err
	}
	if err := verifyLimits(current, spec); err != nil {
		return nil, "", err
	}
	phase := model.PhaseStopped
	if current.State.Running {
		phase = model.PhaseRunning
	}
	return c.endpoints(spec, current), phase, nil
}

func (c *Client) Start(ctx context.Context, environmentID string, spec model.EnvironmentSpec) ([]model.Endpoint, error) {
	if err := c.checkCapabilities(spec); err != nil {
		return nil, err
	}
	current, err := c.managed(ctx, environmentID)
	if err != nil {
		return nil, err
	}
	name := current.ID
	if !current.State.Running {
		if err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(name)+"/start", nil, nil); err != nil {
			return nil, err
		}
	}
	return c.readyEndpoints(ctx, environmentID, name, spec)
}

func (c *Client) Stop(ctx context.Context, environmentID string, graceSeconds int) error {
	current, err := c.managed(ctx, environmentID)
	if err != nil {
		return err
	}
	path := "/containers/" + url.PathEscape(current.ID) + "/stop?t=" + strconv.Itoa(graceSeconds)
	err = c.doJSON(ctx, http.MethodPost, path, nil, nil)
	if isNotModified(err) {
		return nil
	}
	return err
}

func (c *Client) Restart(ctx context.Context, environmentID string, graceSeconds int, spec model.EnvironmentSpec) ([]model.Endpoint, error) {
	if err := c.checkCapabilities(spec); err != nil {
		return nil, err
	}
	managed, err := c.managed(ctx, environmentID)
	if err != nil {
		return nil, err
	}
	name := managed.ID
	path := "/containers/" + url.PathEscape(name) + "/restart?t=" + strconv.Itoa(graceSeconds)
	if err := c.doJSON(ctx, http.MethodPost, path, nil, nil); err != nil {
		return nil, err
	}
	return c.readyEndpoints(ctx, environmentID, name, spec)
}

func (c *Client) Delete(ctx context.Context, environmentID string) error {
	current, err := c.managed(ctx, environmentID)
	if err != nil && !isNotFound(err) {
		return err
	}
	if err == nil {
		if err := c.removeContainer(ctx, current.ID); err != nil && !isNotFound(err) {
			return err
		}
	}
	old, err := c.previous(ctx, environmentID)
	if err != nil && !isNotFound(err) {
		return err
	}
	if err == nil {
		if err := c.removeContainer(ctx, old.ID); err != nil && !isNotFound(err) {
			return err
		}
	}
	network, err := c.network(ctx, resourceName(environmentID), environmentID)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	path := "/networks/" + url.PathEscape(network)
	response, err := c.do(ctx, http.MethodDelete, path, nil, nil)
	if err != nil && !isNotFound(err) {
		return err
	}
	if response != nil {
		response.Body.Close()
	}
	return nil
}

func (c *Client) Logs(ctx context.Context, environmentID string, tail int, since time.Time) ([]string, error) {
	if tail <= 0 || tail > 1000 {
		tail = 200
	}
	current, err := c.managed(ctx, environmentID)
	if err != nil {
		return nil, err
	}
	path := "/containers/" + url.PathEscape(current.ID) + "/logs?stdout=true&stderr=true&timestamps=true&tail=" + strconv.Itoa(tail)
	if !since.IsZero() {
		path += "&since=" + strconv.FormatInt(since.Unix(), 10)
	}
	response, err := c.do(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	// Docker multiplexes stdout and stderr with an eight-byte frame header.
	var lines []string
	for budget := 256 << 10; budget > 0 && len(lines) < tail; {
		var header [8]byte
		if _, err := io.ReadFull(response.Body, header[:]); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		n := int(binary.BigEndian.Uint32(header[4:]))
		if n <= 0 || n > budget {
			break
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(response.Body, buf); err != nil {
			return nil, err
		}
		budget -= n
		line := strings.TrimRight(string(buf), "\r\n")
		lower := strings.ToLower(line)
		for _, marker := range []string{"password", "passwd", "secret", "token", "authorization", "bearer ", "api_key", "api-key", "private key"} {
			if strings.Contains(lower, marker) {
				line = "[redacted]"
				break
			}
		}
		lines = append(lines, line)
	}
	return lines, nil
}

func buildCreateRequest(environmentID string, revision int64, network string, spec model.EnvironmentSpec, diskQuota bool) (map[string]any, error) {
	if !model.ToolImageValid(spec.ResolvedImage) {
		return nil, errors.New("invalid image reference")
	}
	user, err := runAs(spec)
	if err != nil {
		return nil, err
	}
	environment := make([]string, 0, len(spec.Env))
	for _, variable := range spec.Env {
		if variable.ValueFrom != nil {
			return nil, fmt.Errorf("secret reference for %q is not supported by this agent build", variable.Name)
		}
		if variable.Value != nil {
			environment = append(environment, variable.Name+"="+*variable.Value)
		}
	}
	labels := make(map[string]string, len(spec.Labels)+3)
	for key, value := range spec.Labels {
		labels["com.mianyu.user."+key] = value
	}
	labels["com.mianyu.managed"] = "true"
	labels["com.mianyu.environment.id"] = environmentID
	labels["com.mianyu.environment.revision"] = strconv.FormatInt(revision, 10)

	exposedPorts := map[string]map[string]string{}
	portBindings := map[string][]map[string]string{}
	for _, port := range spec.Ports {
		key := strconv.Itoa(port.ContainerPort) + "/" + strings.ToLower(port.Protocol)
		exposedPorts[key] = map[string]string{}
		if port.Exposure != "NONE" {
			hostIP := "127.0.0.1"
			if port.Exposure == "PUBLIC" {
				hostIP = "0.0.0.0"
			}
			hostPort := ""
			if number := spec.HostPorts[port.Name]; number != 0 {
				if number < 1024 || number > 65535 {
					return nil, errors.New("invalid allocated port")
				}
				hostPort = strconv.Itoa(number)
			}
			portBindings[key] = []map[string]string{{"HostIp": hostIP, "HostPort": hostPort}}
		}
	}

	hostConfig := map[string]any{
		"NanoCpus":       spec.Resources.Limits.CPUMilli * 1_000_000,
		"Memory":         spec.Resources.Limits.MemoryMiB * 1024 * 1024,
		"MemorySwap":     spec.Resources.Limits.MemoryMiB * 1024 * 1024,
		"PidsLimit":      spec.Resources.Limits.PIDs,
		"NetworkMode":    network,
		"PortBindings":   portBindings,
		"ReadonlyRootfs": spec.ReadOnlyRootFilesystem,
		"CapDrop":        []string{"ALL"},
		"SecurityOpt":    []string{"no-new-privileges"},
		"RestartPolicy":  map[string]any{"Name": "no", "MaximumRetryCount": 0},
		"LogConfig":      map[string]any{"Type": "local", "Config": map[string]string{"max-size": "10m", "max-file": "3"}},
	}
	if spec.ReadOnlyRootFilesystem {
		hostConfig["Tmpfs"] = map[string]string{
			"/tmp": "rw,noexec,nosuid,size=64m",
			"/run": "rw,noexec,nosuid,size=16m",
		}
	}
	if diskQuota && spec.Resources.Limits.EphemeralDiskGiB > 0 {
		hostConfig["StorageOpt"] = map[string]string{"size": fmt.Sprintf("%dG", spec.Resources.Limits.EphemeralDiskGiB)}
	}
	if spec.VolumePath != "" {
		if !volumePathValid(spec.VolumePath) {
			return nil, errors.New("invalid volume path")
		}
		hostConfig["Mounts"] = []map[string]string{{"Type": "volume", "Source": dataVolumeName(environmentID), "Target": spec.VolumePath}}
	}

	request := map[string]any{
		"Image":        spec.ResolvedImage,
		"User":         user,
		"Env":          environment,
		"Labels":       labels,
		"ExposedPorts": exposedPorts,
		"HostConfig":   hostConfig,
		"NetworkingConfig": map[string]any{
			"EndpointsConfig": map[string]any{network: map[string]any{}},
		},
	}
	if len(spec.Command) > 0 {
		request["Cmd"] = spec.Command
	}
	if len(spec.EntryPoint) > 0 {
		request["Entrypoint"] = spec.EntryPoint
	}
	if h := spec.HealthCheck; h != nil {
		for _, p := range spec.Ports {
			if h.PortName == p.Name {
				request["Healthcheck"] = map[string]any{
					"Test":     []string{"CMD", "wget", "-q", "-O", "/dev/null", fmt.Sprintf("http://127.0.0.1:%d%s", p.ContainerPort, h.Path)},
					"Interval": int64(h.IntervalSeconds) * int64(time.Second), "Timeout": int64(h.TimeoutSeconds) * int64(time.Second), "Retries": h.FailureThreshold,
				}
			}
		}
	}
	return request, nil
}

func probeTimeout(spec model.EnvironmentSpec) time.Duration {
	if h := spec.HealthCheck; h != nil {
		return min(90*time.Second, time.Duration((h.IntervalSeconds+h.TimeoutSeconds)*h.FailureThreshold+5)*time.Second)
	}
	return 30 * time.Second
}

func owns(labels map[string]string, id string) bool {
	return labels["com.mianyu.managed"] == "true" && labels["com.mianyu.environment.id"] == id
}

func (c *Client) managed(ctx context.Context, id string) (containerInspect, error) {
	current, err := c.inspect(ctx, resourceName(id))
	if err == nil && (current.ID == "" || !owns(current.Config.Labels, id)) {
		err = errors.New("refusing to operate on unmanaged container")
	}
	return current, err
}

func (c *Client) network(ctx context.Context, name, id string) (string, error) {
	var existing struct {
		ID     string            `json:"Id"`
		Labels map[string]string `json:"Labels"`
	}
	err := c.doJSON(ctx, "GET", "/networks/"+url.PathEscape(name), nil, &existing)
	if err == nil && (existing.ID == "" || !owns(existing.Labels, id)) {
		err = errors.New("refusing to operate on unmanaged network")
	}
	return existing.ID, err
}

func (c *Client) ensureNetwork(ctx context.Context, name, environmentID string) error {
	if _, err := c.network(ctx, name, environmentID); err == nil {
		return nil
	} else if !isNotFound(err) {
		return err
	}
	request := map[string]any{
		"Name":       name,
		"Driver":     "bridge",
		"Internal":   false,
		"Attachable": false,
		"Labels": map[string]string{
			"com.mianyu.managed":        "true",
			"com.mianyu.environment.id": environmentID,
		},
	}
	return c.doJSON(ctx, http.MethodPost, "/networks/create", request, nil)
}

func (c *Client) waitUntilReady(ctx context.Context, name string, timeout time.Duration) (containerInspect, error) {
	deadline := time.Now().Add(timeout)
	for {
		current, err := c.inspect(ctx, name)
		if err != nil {
			return containerInspect{}, err
		}
		if !current.State.Running {
			return containerInspect{}, fmt.Errorf("container exited with code %d", current.State.ExitCode)
		}
		if current.State.Health == nil || current.State.Health.Status == "healthy" {
			return current, nil
		}
		if current.State.Health.Status == "unhealthy" {
			return containerInspect{}, errors.New("container health check failed")
		}
		if time.Now().After(deadline) {
			return containerInspect{}, errors.New("container did not become healthy before timeout")
		}
		select {
		case <-ctx.Done():
			return containerInspect{}, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (c *Client) inspect(ctx context.Context, name string) (containerInspect, error) {
	var current containerInspect
	if err := c.doJSON(ctx, http.MethodGet, "/containers/"+url.PathEscape(name)+"/json", nil, &current); err != nil {
		return containerInspect{}, err
	}
	return current, nil
}

func (c *Client) removeContainer(ctx context.Context, name string) error {
	response, err := c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(name)+"?force=true&v=true", nil, nil)
	if response != nil {
		response.Body.Close()
	}
	return err
}

func (c *Client) endpoints(spec model.EnvironmentSpec, current containerInspect) []model.Endpoint {
	endpoints := make([]model.Endpoint, 0, len(spec.Ports))
	for _, port := range spec.Ports {
		endpoint := model.Endpoint{
			Name: port.Name, Protocol: port.Protocol, ContainerPort: port.ContainerPort, Exposure: port.Exposure,
		}
		key := strconv.Itoa(port.ContainerPort) + "/" + strings.ToLower(port.Protocol)
		if bindings := current.NetworkSettings.Ports[key]; len(bindings) > 0 {
			endpoint.Host = c.advertiseAddress
			if port.Exposure == "PROJECT" {
				endpoint.Host = "127.0.0.1"
			}
			endpoint.HostPort, _ = strconv.Atoi(bindings[0].HostPort)
			scheme := strings.ToLower(port.Protocol)
			if port.Protocol == "TCP" && port.Name == "http" {
				scheme = "http"
			}
			endpoint.URL = scheme + "://" + net.JoinHostPort(endpoint.Host, strconv.Itoa(endpoint.HostPort))
		}
		endpoints = append(endpoints, endpoint)
	}
	return endpoints
}

func (c *Client) doJSON(ctx context.Context, method, path string, requestBody any, responseBody any) error {
	response, err := c.do(ctx, method, path, requestBody, map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if responseBody == nil || response.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, response.Body)
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(responseBody); err != nil {
		return fmt.Errorf("decode Docker response: %w", err)
	}
	return nil
}

func (c *Client) do(ctx context.Context, method, path string, requestBody any, headers map[string]string) (*http.Response, error) {
	if path != "/_ping" && path != "/version" {
		minor := c.apiMinor.Load()
		if minor == 0 {
			minor = 44
		}
		path = fmt.Sprintf("/v1.%d%s", minor, path)
	}
	var body io.Reader
	if stream, ok := requestBody.(io.Reader); ok {
		body = stream
	} else if requestBody != nil {
		data, err := json.Marshal(requestBody)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		defer response.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		var message struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(data, &message) != nil || message.Message == "" {
			message.Message = strings.TrimSpace(string(data))
		}
		return nil, &APIError{StatusCode: response.StatusCode, Message: message.Message}
	}
	return response, nil
}

func resourceName(environmentID string) string {
	clean := strings.ToLower(environmentID)
	clean = strings.ReplaceAll(clean, "_", "-")
	if len(clean) > 55 {
		clean = clean[:55]
	}
	return "mianyu-" + clean
}

func isNotFound(err error) bool {
	var apiError *APIError
	return errors.As(err, &apiError) && apiError.StatusCode == http.StatusNotFound
}

func isNotModified(err error) bool {
	var apiError *APIError
	return errors.As(err, &apiError) && apiError.StatusCode == http.StatusNotModified
}
