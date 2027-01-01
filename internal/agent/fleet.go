package agent

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/mianyu-cloud/mianyu-docker/internal/model"
)

type fleetSampler interface {
	FleetSample(context.Context, model.FleetTarget) (model.FleetSample, error)
}

func (a *Agent) sampleFleet(ctx context.Context) {
	sampler, ok := a.runtime.(fleetSampler)
	if !ok {
		return
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := a.collectFleet(ctx, sampler); err != nil && ctx.Err() == nil {
				a.logger.Warn("node metrics unavailable", "error", err)
			}
		}
	}
}

func (a *Agent) collectFleet(ctx context.Context, sampler fleetSampler) error {
	path := "/internal/v1/agents/" + url.PathEscape(a.config.ID) + "/"
	var targets []model.FleetTarget
	if err := a.request(ctx, http.MethodPost, path+"targets", nil, &targets, nil); err != nil || len(targets) == 0 {
		return err
	}
	// Docker stats waits for a pair of reads. Keep concurrency bounded and
	// separate from the heartbeat and task execution loops.
	var workers sync.WaitGroup
	jobs := make(chan model.FleetTarget, len(targets))
	results := make(chan model.FleetSample, len(targets))
	for _, target := range targets {
		jobs <- target
	}
	close(jobs)
	for range min(8, len(targets)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for target := range jobs {
				if ctx.Err() != nil {
					return
				}
				check, cancel := context.WithTimeout(ctx, 6*time.Second)
				sample, err := sampler.FleetSample(check, target)
				cancel()
				if err == nil {
					results <- sample
				}
			}
		}()
	}
	workers.Wait()
	close(results)
	samples := make([]model.FleetSample, 0, len(results))
	for sample := range results {
		samples = append(samples, sample)
	}
	if len(samples) < len(targets) && ctx.Err() == nil {
		a.logger.Warn("incomplete node metrics", "missed", len(targets)-len(samples))
	}
	if len(samples) == 0 {
		return ctx.Err()
	}
	return a.request(ctx, http.MethodPost, path+"samples", samples, nil, nil)
}
