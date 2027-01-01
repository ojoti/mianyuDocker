package docker

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

type fleetCPU struct {
	Usage struct {
		Total  int64   `json:"total_usage"`
		PerCPU []int64 `json:"percpu_usage"`
	} `json:"cpu_usage"`
	System int64 `json:"system_cpu_usage"`
	Online int   `json:"online_cpus"`
}

// Only a 404 on the managed name is evidence of a missing container.
// A transient Engine error, failed stats request or foreign label is not.
func (c *Client) FleetSample(ctx context.Context, target model.FleetTarget) (model.FleetSample, error) {
	sample := model.FleetSample{FleetTarget: target}
	var current struct {
		containerInspect
		SizeRW *int64 `json:"SizeRw"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/containers/"+url.PathEscape(resourceName(target.EnvironmentID))+"/json?size=true", nil, &current)
	if isNotFound(err) {
		sample.State = "MISSING"
		return sample, nil
	}
	if err != nil {
		return sample, err
	}
	if current.ID == "" || !owns(current.Config.Labels, target.EnvironmentID) {
		return sample, errors.New("refusing to sample unmanaged container")
	}
	sample.ContainerID = current.ID
	if current.SizeRW != nil && *current.SizeRW >= 0 {
		sample.DiskBytes = current.SizeRW
	}
	if !current.State.Running {
		if current.State.Status != "exited" && current.State.Status != "dead" && current.State.Status != "created" {
			return sample, errors.New("container state is not stable")
		}
		sample.State = "STOPPED"
		return sample, nil
	}
	sample.State = "RUNNING"
	if current.State.Health != nil && current.State.Health.Status == "unhealthy" {
		sample.State = "UNHEALTHY"
	}
	var stats struct {
		Current  fleetCPU `json:"cpu_stats"`
		Previous fleetCPU `json:"precpu_stats"`
		Memory   struct {
			Usage int64 `json:"usage"`
		} `json:"memory_stats"`
		Networks map[string]struct {
			RX int64 `json:"rx_bytes"`
			TX int64 `json:"tx_bytes"`
		} `json:"networks"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/containers/"+url.PathEscape(current.ID)+"/stats?stream=false", nil, &stats); err != nil {
		return sample, err
	}
	usage, system := stats.Current.Usage.Total-stats.Previous.Usage.Total, stats.Current.System-stats.Previous.System
	if usage > 0 && system > 0 && stats.Previous.System > 0 {
		cpus := stats.Current.Online
		if cpus <= 0 {
			cpus = max(1, len(stats.Current.Usage.PerCPU))
		}
		sample.CPUPercent = 100 * float64(usage) / float64(system) * float64(cpus)
	}
	sample.MemoryBytes = stats.Memory.Usage
	for _, network := range stats.Networks {
		sample.RXBytes += network.RX
		sample.TXBytes += network.TX
	}
	return sample, nil
}
