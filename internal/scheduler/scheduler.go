package scheduler

import (
	"context"
	"log/slog"
	"time"

	"github.com/mianyu-cloud/mianyu-docker/internal/config"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

func Run(ctx context.Context, db *store.DB, cfg config.ControlPlane, logger *slog.Logger) {
	ticker := time.NewTicker(cfg.SchedulerInterval)
	defer ticker.Stop()
	cleanup := time.NewTicker(15 * time.Minute)
	defer cleanup.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-cleanup.C:
			if err := db.CleanFleet(ctx); err != nil && ctx.Err() == nil {
				logger.Error("clean fleet metrics", "error", err)
			}
		case <-ticker.C:
			if err := db.Reconcile(ctx, cfg.NodeOfflineAfter, cfg.AllowPublicPorts); err != nil && ctx.Err() == nil {
				logger.Error("reconcile environments", "error", err)
			}
		}
	}
}
