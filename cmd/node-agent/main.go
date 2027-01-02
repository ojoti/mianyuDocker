package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/ojoti/mianyuDocker/internal/agent"
	"github.com/ojoti/mianyuDocker/internal/config"
	dockerruntime "github.com/ojoti/mianyuDocker/internal/runtime/docker"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := config.LoadAgent()
	if err != nil {
		logger.Error("invalid configuration", "error", err)
		os.Exit(1)
	}
	runtimeClient, err := dockerruntime.New(cfg.DockerHost, cfg.AdvertiseAddress, cfg.DiskQuotaSupported)
	if err != nil {
		logger.Error("create Docker client", "error", err)
		os.Exit(1)
	}
	if err := runtimeClient.ConfigureLimits(cfg.BandwidthSupported, cfg.QuotaVolumeDriver); err != nil {
		logger.Error("invalid node resource policy", "error", err)
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	worker := agent.New(cfg, runtimeClient, logger)
	if err := worker.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("agent stopped", "error", err)
		os.Exit(1)
	}
}
