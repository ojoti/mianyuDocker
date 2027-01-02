package agent

import (
	"context"
	"net/url"
	"slices"
	"time"

	"github.com/ojoti/mianyuDocker/internal/model"
)

type resourceCleaner interface {
	ManagedIDs(context.Context) ([]string, error)
	CleanDeleted(context.Context, model.CleanupTarget) error
}

func (a *Agent) reconcileResources(ctx context.Context) {
	cleaner, ok := a.runtime.(resourceCleaner)
	if !ok {
		return
	}
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check, cancel := context.WithTimeout(ctx, 2*time.Minute)
			if err := a.sweep(check, cleaner); err != nil && ctx.Err() == nil {
				a.logger.Warn("resource reconciliation incomplete", "error", err)
			}
			cancel()
		}
	}
}

func (a *Agent) sweep(ctx context.Context, cleaner resourceCleaner) error {
	ids, err := cleaner.ManagedIDs(ctx)
	if err != nil {
		return err
	}
	path := "/internal/v1/agents/" + url.PathEscape(a.config.ID) + "/cleanup"
	for batch := range slices.Chunk(ids, 200) {
		var targets []model.CleanupTarget
		if err := a.request(ctx, "POST", path, batch, &targets, nil); err != nil {
			return err
		}
		for _, target := range targets {
			if !slices.Contains(batch, target.EnvironmentID) {
				continue
			}
			if err := cleaner.CleanDeleted(ctx, target); err != nil {
				a.logger.Warn("skipping orphan resources", "environmentId", target.EnvironmentID)
				continue
			}
			a.logger.Info("reconciled deleted environment", "environmentId", target.EnvironmentID)
		}
	}
	return nil
}
