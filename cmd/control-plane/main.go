package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/mianyu-cloud/mianyu-docker/internal/api"
	"github.com/mianyu-cloud/mianyu-docker/internal/auth"
	"github.com/mianyu-cloud/mianyu-docker/internal/config"
	"github.com/mianyu-cloud/mianyu-docker/internal/scheduler"
	"github.com/mianyu-cloud/mianyu-docker/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	// 1. 加载配置
	cfg, err := config.LoadControlPlane()
	if err != nil {
		logger.Error("配置无效", "error", err)
		os.Exit(1)
	}
	if len(os.Args) > 1 {
		if err := check(cfg, os.Args[1]); err != nil {
			logger.Error("installation check failed", "error", err)
			os.Exit(1)
		}
		return
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// 2. 创建数据库连接
	db, err := store.New(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("创建数据库连接失败", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	// 3. 执行迁移
	if err := db.RunMigrations(ctx, cfg.MigrationsDir); err != nil {
		logger.Error("执行数据库迁移失败", "error", err)
		os.Exit(1)
	}

	// 4. 创建 TokenService
	tokenService := auth.NewTokenService(cfg.JWTSecret)

	if err := scheduler.RegisterWebhook(ctx, db, cfg); err != nil {
		logger.Error("webhook registration failed", "error", err)
		os.Exit(1)
	}
	server := api.NewServer(cfg, db, tokenService, logger)
	go scheduler.Run(ctx, db, cfg, logger)
	go scheduler.RunWebhooks(ctx, db, cfg, logger)
	go scheduler.RunAlerts(ctx, db, cfg, logger)

	logger.Info("控制面启动", "addr", cfg.HTTPAddr)
	if err := server.Start(ctx); err != nil {
		logger.Error("服务器错误", "error", err)
		os.Exit(1)
	}

	logger.Info("正在关闭服务器...")
	if err := server.Shutdown(context.Background()); err != nil {
		logger.Error("服务器关闭失败", "error", err)
	}
	logger.Info("控制面已停止")
}
