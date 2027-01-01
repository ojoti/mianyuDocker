package model

import "time"

// ResourceVersion changes on every lifecycle transition, including stop/start
// without a change in the immutable configuration revision.
type FleetTarget struct {
	EnvironmentID   string    `json:"environmentId"`
	ResourceVersion int64     `json:"resourceVersion"`
	CollectedAt     time.Time `json:"collectedAt"`
}

type FleetSample struct {
	FleetTarget
	State       string  `json:"state"`
	ContainerID string  `json:"containerId,omitempty"`
	CPUPercent  float64 `json:"cpuPercent"`
	MemoryBytes int64   `json:"memoryBytes"`
	DiskBytes   *int64  `json:"diskBytes,omitempty"`
	RXBytes     int64   `json:"rxBytes"`
	TXBytes     int64   `json:"txBytes"`
}
