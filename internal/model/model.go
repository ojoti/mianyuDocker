package model

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	PhasePending      = "PENDING"
	PhaseScheduling   = "SCHEDULING"
	PhasePullingImage = "PULLING_IMAGE"
	PhaseProvisioning = "PROVISIONING"
	PhaseRunning      = "RUNNING"
	PhaseStopping     = "STOPPING"
	PhaseStopped      = "STOPPED"
	PhaseUpdating     = "UPDATING"
	PhaseExpiring     = "EXPIRING"
	PhaseFailed       = "FAILED"
	PhaseDeleting     = "DELETING"
	PhaseDeleted      = "DELETED"

	DesiredRunning = "RUNNING"
	DesiredStopped = "STOPPED"
	DesiredDeleted = "DELETED"

	OperationQueued    = "QUEUED"
	OperationRunning   = "RUNNING"
	OperationSucceeded = "SUCCEEDED"
	OperationFailed    = "FAILED"
	OperationCanceled  = "CANCELED"
)

var namePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
var variablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]{0,127}$`)
var probePath = regexp.MustCompile(`^/[a-zA-Z0-9._/-]*$`)

type ResourceValues struct {
	CPUMilli         int64 `json:"cpuMilli"`
	MemoryMiB        int64 `json:"memoryMiB"`
	EphemeralDiskGiB int64 `json:"ephemeralDiskGiB,omitempty"`
	PIDs             int64 `json:"pids,omitempty"`
}

type Resources struct {
	Requests ResourceValues `json:"requests"`
	Limits   ResourceValues `json:"limits"`
}

type SecretKeyRef struct {
	SecretID string `json:"secretId"`
	Key      string `json:"key"`
}

type ValueFrom struct {
	SecretKeyRef *SecretKeyRef `json:"secretKeyRef,omitempty"`
}

type EnvironmentVariable struct {
	Name      string     `json:"name"`
	Value     *string    `json:"value,omitempty"`
	ValueFrom *ValueFrom `json:"valueFrom,omitempty"`
}

type Port struct {
	Name          string `json:"name"`
	ContainerPort int    `json:"containerPort"`
	Protocol      string `json:"protocol"`
	Exposure      string `json:"exposure"`
}

type HealthCheck struct {
	Type             string `json:"type"`
	PortName         string `json:"portName,omitempty"`
	Path             string `json:"path,omitempty"`
	IntervalSeconds  int    `json:"intervalSeconds,omitempty"`
	TimeoutSeconds   int    `json:"timeoutSeconds,omitempty"`
	FailureThreshold int    `json:"failureThreshold,omitempty"`
}

type Lifecycle struct {
	TTLSeconds             int64 `json:"ttlSeconds,omitempty"`
	StopGracePeriodSeconds int   `json:"stopGracePeriodSeconds,omitempty"`
	DeleteOnExpiry         *bool `json:"deleteOnExpiry,omitempty"`
}

type Callback struct {
	WebhookID string `json:"webhookId"`
}

type Image struct {
	Ref                   string `json:"ref"`
	PullPolicy            string `json:"pullPolicy,omitempty"`
	RegistryCredentialRef string `json:"registryCredentialRef,omitempty"`
}

type CreateEnvironmentRequest struct {
	NodeID            string                `json:"nodeId,omitempty"`
	Region            string                `json:"region,omitempty"`
	PortCount         int                   `json:"portCount,omitempty"`
	UploadMbps        int64                 `json:"uploadMbps,omitempty"`
	DownloadMbps      int64                 `json:"downloadMbps,omitempty"`
	VolumeGiB         int64                 `json:"volumeGiB,omitempty"`
	ClientReferenceID string                `json:"clientReferenceId,omitempty"`
	Name              string                `json:"name"`
	Description       string                `json:"description,omitempty"`
	TemplateID        string                `json:"templateId,omitempty"`
	TemplateVersion   int64                 `json:"templateVersion,omitempty"`
	Image             *Image                `json:"image,omitempty"`
	Resources         Resources             `json:"resources"`
	Env               []EnvironmentVariable `json:"env,omitempty"`
	Ports             []Port                `json:"ports,omitempty"`
	HealthCheck       *HealthCheck          `json:"healthCheck,omitempty"`
	Lifecycle         Lifecycle             `json:"lifecycle,omitempty"`
	Labels            map[string]string     `json:"labels,omitempty"`
	Callback          *Callback             `json:"callback,omitempty"`
}

type UpdateEnvironmentRequest struct {
	Resources *Resources `json:"resources,omitempty"`
	Lifecycle *Lifecycle `json:"lifecycle,omitempty"`
}

type EnvironmentSpec struct {
	CreateEnvironmentRequest
	VolumePath             string         `json:"volumePath,omitempty"`
	HostPorts              map[string]int `json:"hostPorts,omitempty"`
	RunAs                  string         `json:"runAs,omitempty"`
	EntryPoint             []string       `json:"entryPoint,omitempty"`
	Command                []string       `json:"command,omitempty"`
	PullPolicy             string         `json:"pullPolicy"`
	ResolvedImage          string         `json:"resolvedImage"`
	ReadOnlyRootFilesystem bool           `json:"readOnlyRootFilesystem"`
}

type Endpoint struct {
	Name          string `json:"name"`
	Protocol      string `json:"protocol"`
	ContainerPort int    `json:"containerPort"`
	Exposure      string `json:"exposure"`
	Host          string `json:"host,omitempty"`
	HostPort      int    `json:"hostPort,omitempty"`
	URL           string `json:"url,omitempty"`
}

type EnvironmentStatus struct {
	DesiredState     string     `json:"desiredState"`
	Phase            string     `json:"phase"`
	ObservedRevision int64      `json:"observedRevision"`
	Reason           string     `json:"reason,omitempty"`
	Message          string     `json:"message,omitempty"`
	NodeID           string     `json:"nodeId,omitempty"`
	StartedAt        *time.Time `json:"startedAt,omitempty"`
	ExpiresAt        *time.Time `json:"expiresAt,omitempty"`
	Endpoints        []Endpoint `json:"endpoints,omitempty"`
}

type Environment struct {
	ID                string            `json:"id"`
	TenantID          string            `json:"-"`
	ProjectID         string            `json:"projectId"`
	ClientReferenceID string            `json:"clientReferenceId,omitempty"`
	OrderID           string            `json:"orderId,omitempty"`
	Name              string            `json:"name"`
	Description       string            `json:"description,omitempty"`
	Revision          int64             `json:"revision"`
	Spec              EnvironmentSpec   `json:"spec"`
	Status            EnvironmentStatus `json:"status"`
	CreatedAt         time.Time         `json:"createdAt"`
	UpdatedAt         time.Time         `json:"updatedAt"`
}

type OperationError struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details,omitempty"`
	Retryable bool           `json:"retryable"`
}

type Operation struct {
	ID                 string          `json:"id"`
	TenantID           string          `json:"-"`
	ProjectID          string          `json:"projectId"`
	Type               string          `json:"type"`
	ResourceID         string          `json:"resourceId"`
	EnvironmentName    string          `json:"environmentName"`
	TargetRevision     int64           `json:"targetRevision"`
	Status             string          `json:"status"`
	Progress           int             `json:"progress"`
	Error              *OperationError `json:"error,omitempty"`
	RetriedOperationID string          `json:"retriedOperationId,omitempty"`
	CreatedAt          time.Time       `json:"createdAt"`
	StartedAt          *time.Time      `json:"startedAt,omitempty"`
	FinishedAt         *time.Time      `json:"finishedAt,omitempty"`
}

type NodeCapacity struct {
	CPUMilli         int64 `json:"cpuMilli"`
	MemoryMiB        int64 `json:"memoryMiB"`
	EphemeralDiskGiB int64 `json:"ephemeralDiskGiB"`
}

type NodeCapabilities struct {
	RestoreOnCreate bool `json:"restoreOnCreate,omitempty"`
	DiskQuota       bool `json:"diskQuota"`
	Bandwidth       bool `json:"bandwidth,omitempty"`
	VolumeQuota     bool `json:"volumeQuota,omitempty"`
}

type NodeRegistration struct {
	ID               string           `json:"id"`
	Name             string           `json:"name"`
	AdvertiseAddress string           `json:"advertiseAddress"`
	Capacity         NodeCapacity     `json:"capacity"`
	Capabilities     NodeCapabilities `json:"capabilities"`
	DockerVersion    string           `json:"dockerVersion,omitempty"`
}

type CleanupTarget struct {
	EnvironmentID string `json:"environmentId"`
	Volume        bool   `json:"volume"`
}

type AgentTask struct {
	InitialRestore *ToolRequest     `json:"initialRestore,omitempty"`
	Tool           *ToolRequest     `json:"tool,omitempty"`
	DesiredState   string           `json:"desiredState,omitempty"`
	LogLimit       int              `json:"logLimit,omitempty"`
	LogSince       time.Time        `json:"logSince,omitzero"`
	ID             string           `json:"id"`
	NodeID         string           `json:"nodeId"`
	EnvironmentID  string           `json:"environmentId"`
	OperationID    string           `json:"operationId"`
	Action         string           `json:"action"`
	Revision       int64            `json:"revision"`
	Spec           EnvironmentSpec  `json:"spec"`
	PreviousSpec   *EnvironmentSpec `json:"previousSpec,omitempty"`
	LeaseToken     string           `json:"leaseToken"`
	CreatedAt      time.Time        `json:"createdAt"`
	TenantID       string           `json:"-"`
	ProjectID      string           `json:"-"`
}

type TaskProgress struct {
	LeaseToken string `json:"leaseToken"`
	Phase      string `json:"phase"`
	Progress   int    `json:"progress"`
	Message    string `json:"message,omitempty"`
}

type TaskResult struct {
	RolledBack bool            `json:"rolledBack,omitempty"`
	Tool       *ToolResult     `json:"tool,omitempty"`
	Logs       []string        `json:"logs,omitempty"`
	LeaseToken string          `json:"leaseToken"`
	Success    bool            `json:"success"`
	Phase      string          `json:"phase"`
	Endpoints  []Endpoint      `json:"endpoints,omitempty"`
	Error      *OperationError `json:"error,omitempty"`
	Cleaned    bool            `json:"cleaned,omitempty"`
}

type ResourcePolicy struct {
	MinCPU      int64 `json:"minCpuMilli"`
	MaxCPU      int64 `json:"maxCpuMilli"`
	MinMemory   int64 `json:"minMemoryMiB"`
	MaxMemory   int64 `json:"maxMemoryMiB"`
	MinDisk     int64 `json:"minDiskGiB"`
	MaxDisk     int64 `json:"maxDiskGiB"`
	DefaultPIDs int64 `json:"defaultPids"`
}

type Template struct {
	Status         string         `json:"-"`
	ID             string         `json:"id"`
	ProjectID      string         `json:"projectId,omitempty"`
	Name           string         `json:"name"`
	Description    string         `json:"description,omitempty"`
	Version        int64          `json:"version"`
	Image          string         `json:"image"`
	Command        []string       `json:"-"`
	EntryPoint     []string       `json:"-"`
	VolumePath     string         `json:"volumePath,omitempty"`
	RunAs          string         `json:"runAs,omitempty"`
	PullPolicy     string         `json:"pullPolicy"`
	Ports          []Port         `json:"ports"`
	AllowedEnv     []string       `json:"allowedEnv"`
	HealthCheck    *HealthCheck   `json:"healthCheck,omitempty"`
	ResourcePolicy ResourcePolicy `json:"resourcePolicy"`
}

func (t Template) Resolve(r CreateEnvironmentRequest) (EnvironmentSpec, error) {
	r.TemplateVersion = t.Version
	if r.Ports == nil {
		r.Ports = slices.Clone(t.Ports)
	}
	if r.Labels == nil {
		r.Labels = map[string]string{}
	}
	r.ApplyDefaults()
	if r.PortCount > 0 {
		count := 0
		for i := range r.Ports {
			if r.Ports[i].Exposure != "NONE" {
				count++
				if count > r.PortCount {
					r.Ports[i].Exposure = "NONE"
				}
			}
		}
		if count < r.PortCount {
			return EnvironmentSpec{}, errors.New("requested more ports than the template publishes")
		}
	}
	if r.Resources.Limits.PIDs == 0 {
		r.Resources.Limits.PIDs = t.ResourcePolicy.DefaultPIDs
	}
	if r.HealthCheck == nil && t.HealthCheck != nil {
		for _, p := range r.Ports {
			if p.Name == t.HealthCheck.PortName {
				r.HealthCheck = t.HealthCheck
			}
		}
	}
	if err := r.Validate(); err != nil {
		return EnvironmentSpec{}, err
	}
	if r.VolumeGiB > 0 && t.VolumePath == "" {
		return EnvironmentSpec{}, errors.New("volumeGiB requires a template with a persistent data volume")
	}
	for _, v := range r.Env {
		if v.ValueFrom != nil || !slices.Contains(t.AllowedEnv, v.Name) {
			return EnvironmentSpec{}, fmt.Errorf("template does not allow variable %q", v.Name)
		}
	}
	for _, p := range r.Ports {
		if !slices.ContainsFunc(t.Ports, func(v Port) bool {
			return v.Name == p.Name && v.Protocol == p.Protocol && v.ContainerPort == p.ContainerPort
		}) {
			return EnvironmentSpec{}, fmt.Errorf("port %q is not declared by template", p.Name)
		}
	}
	res, policy := r.Resources.Limits, t.ResourcePolicy
	if res.CPUMilli < policy.MinCPU || res.CPUMilli > policy.MaxCPU || res.MemoryMiB < policy.MinMemory || res.MemoryMiB > policy.MaxMemory ||
		(res.EphemeralDiskGiB > 0 && (res.EphemeralDiskGiB < policy.MinDisk || res.EphemeralDiskGiB > policy.MaxDisk)) {
		return EnvironmentSpec{}, errors.New("resources outside template policy")
	}
	return EnvironmentSpec{CreateEnvironmentRequest: r, ResolvedImage: t.Image, Command: t.Command, EntryPoint: t.EntryPoint,
		VolumePath: t.VolumePath, RunAs: t.RunAs, PullPolicy: t.PullPolicy, ReadOnlyRootFilesystem: res.EphemeralDiskGiB == 0}, nil
}

type Quota struct {
	CPUMilli         int64 `json:"cpuMilli"`
	MemoryMiB        int64 `json:"memoryMiB"`
	EphemeralDiskGiB int64 `json:"ephemeralDiskGiB"`
	Environments     int64 `json:"environments"`
}

type QuotaResponse struct {
	Quota    Quota `json:"quota"`
	Reserved Quota `json:"reserved"`
}

type APIError struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details,omitempty"`
	Retryable bool           `json:"retryable"`
}

func (r *CreateEnvironmentRequest) ApplyDefaults() {
	if r.Lifecycle.TTLSeconds == 0 {
		r.Lifecycle.TTLSeconds = 86400
	}
	if r.Lifecycle.StopGracePeriodSeconds == 0 {
		r.Lifecycle.StopGracePeriodSeconds = 20
	}
	if r.Lifecycle.DeleteOnExpiry == nil {
		value := true
		r.Lifecycle.DeleteOnExpiry = &value
	}
	for i := range r.Ports {
		r.Ports[i].Protocol = strings.ToUpper(r.Ports[i].Protocol)
		r.Ports[i].Exposure = strings.ToUpper(r.Ports[i].Exposure)
	}
	if r.Image != nil && r.Image.PullPolicy == "" {
		r.Image.PullPolicy = "IF_NOT_PRESENT"
	}
}

func (r CreateEnvironmentRequest) Validate() error {
	if r.UploadMbps < 0 || r.UploadMbps > 1_000_000 || r.DownloadMbps < 0 || r.DownloadMbps > 1_000_000 {
		return errors.New("uploadMbps and downloadMbps must be between 0 and 1000000")
	}
	if r.VolumeGiB < 0 || r.VolumeGiB > 200 {
		return errors.New("volumeGiB must be between 0 and 200")
	}
	if len(r.NodeID) > 128 || len(r.Region) > 128 || r.PortCount < 0 || r.PortCount > 10 {
		return errors.New("invalid node, region or port count")
	}
	if len(r.ClientReferenceID) > 255 || len(r.Description) > 2048 || r.TemplateVersion < 0 || len(r.TemplateID) > 128 {
		return errors.New("invalid reference, description or template")
	}
	if r.Lifecycle.DeleteOnExpiry != nil && !*r.Lifecycle.DeleteOnExpiry {
		return errors.New("deleteOnExpiry must be true")
	}
	if !namePattern.MatchString(r.Name) {
		return errors.New("name must contain 1-63 lowercase letters, digits, or hyphens")
	}
	if (r.TemplateID == "") == (r.Image == nil) {
		return errors.New("exactly one of templateId or image is required")
	}
	if r.Image != nil && strings.TrimSpace(r.Image.Ref) == "" {
		return errors.New("image.ref is required")
	}
	if err := r.Resources.Validate(); err != nil {
		return err
	}
	if r.Lifecycle.TTLSeconds < 600 || r.Lifecycle.TTLSeconds > 30*24*60*60 {
		return errors.New("lifecycle.ttlSeconds must be between 600 and 2592000")
	}
	if r.Lifecycle.StopGracePeriodSeconds < 1 || r.Lifecycle.StopGracePeriodSeconds > 300 {
		return errors.New("lifecycle.stopGracePeriodSeconds must be between 1 and 300")
	}
	if len(r.Ports) > 10 {
		return errors.New("at most 10 ports are allowed")
	}
	portNames := make(map[string]struct{}, len(r.Ports))
	portNumbers := make(map[string]bool, len(r.Ports))
	for _, port := range r.Ports {
		if !namePattern.MatchString(port.Name) || port.ContainerPort < 1 || port.ContainerPort > 65535 {
			return errors.New("each port needs a name and containerPort between 1 and 65535")
		}
		if port.Protocol != "TCP" && port.Protocol != "UDP" {
			return fmt.Errorf("port %q protocol must be TCP or UDP", port.Name)
		}
		if port.Exposure != "NONE" && port.Exposure != "PROJECT" && port.Exposure != "PUBLIC" {
			return fmt.Errorf("port %q exposure must be NONE, PROJECT, or PUBLIC", port.Name)
		}
		if _, exists := portNames[port.Name]; exists {
			return fmt.Errorf("port name %q is duplicated", port.Name)
		}
		portNames[port.Name] = struct{}{}
		key := fmt.Sprintf("%d/%s", port.ContainerPort, port.Protocol)
		if portNumbers[key] {
			return errors.New("duplicate port mapping")
		}
		portNumbers[key] = true
	}
	if h := r.HealthCheck; h != nil {
		if h.Type != "HTTP" || !probePath.MatchString(h.Path) || len(h.Path) > 512 ||
			h.IntervalSeconds < 1 || h.IntervalSeconds > 60 || h.TimeoutSeconds < 1 || h.TimeoutSeconds > 30 ||
			h.FailureThreshold < 1 || h.FailureThreshold > 10 ||
			!slices.ContainsFunc(r.Ports, func(p Port) bool { return p.Name == h.PortName && p.Protocol == "TCP" }) {
			return errors.New("invalid HTTP health check or portName")
		}
	}
	if len(r.Env) > 128 {
		return errors.New("at most 128 environment variables are allowed")
	}
	envNames := make(map[string]struct{}, len(r.Env))
	for _, variable := range r.Env {
		if !variablePattern.MatchString(variable.Name) || (variable.Value != nil && (len(*variable.Value) > 4096 || strings.ContainsRune(*variable.Value, 0))) {
			return errors.New("environment variable name is required")
		}
		if (variable.Value == nil) == (variable.ValueFrom == nil) {
			return fmt.Errorf("environment variable %q must set exactly one of value or valueFrom", variable.Name)
		}
		if _, exists := envNames[variable.Name]; exists {
			return fmt.Errorf("environment variable %q is duplicated", variable.Name)
		}
		envNames[variable.Name] = struct{}{}
	}
	if len(r.Labels) > 32 {
		return errors.New("at most 32 labels are allowed")
	}
	for key := range r.Labels {
		if strings.HasPrefix(strings.ToLower(key), "platform.") || strings.HasPrefix(strings.ToLower(key), "com.mianyu.") {
			return fmt.Errorf("label %q uses a reserved prefix", key)
		}
	}
	return nil
}

func (r Resources) Validate() error {
	if r.Requests.PIDs != 0 {
		return errors.New("pids belongs only in limits")
	}
	for name, value := range map[string]int64{
		"requests.cpuMilli": r.Requests.CPUMilli,
		"limits.cpuMilli":   r.Limits.CPUMilli,
	} {
		if value < 100 || value > 8000 || value%100 != 0 {
			return fmt.Errorf("%s must be 100-8000 in steps of 100", name)
		}
	}
	for name, value := range map[string]int64{
		"requests.memoryMiB": r.Requests.MemoryMiB,
		"limits.memoryMiB":   r.Limits.MemoryMiB,
	} {
		if value < 128 || value > 32768 {
			return fmt.Errorf("%s must be between 128 and 32768", name)
		}
	}
	if r.Requests.EphemeralDiskGiB < 0 || r.Limits.EphemeralDiskGiB < 0 || r.Requests.EphemeralDiskGiB > 200 || r.Limits.EphemeralDiskGiB > 200 {
		return errors.New("ephemeralDiskGiB must be between 0 and 200")
	}
	if r.Limits.PIDs < 64 || r.Limits.PIDs > 4096 {
		return errors.New("limits.pids must be between 64 and 4096")
	}
	if r.Requests.CPUMilli != r.Limits.CPUMilli || r.Requests.MemoryMiB != r.Limits.MemoryMiB || r.Requests.EphemeralDiskGiB != r.Limits.EphemeralDiskGiB {
		return errors.New("each environment requires CPU, memory, and ephemeral disk requests to equal limits")
	}
	return nil
}
