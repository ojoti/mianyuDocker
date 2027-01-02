package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	contract "github.com/ojoti/mianyuDocker/api"
	"github.com/ojoti/mianyuDocker/internal/auth"
	"github.com/ojoti/mianyuDocker/internal/config"
	"github.com/ojoti/mianyuDocker/internal/store"
)

// Server 是控制面 HTTP 服务器，聚合了所有路由和中间件配置。
type Server struct {
	ingress      ingressConfig
	store        *store.DB
	tokenService *auth.TokenService
	cfg          config.ControlPlane
	logger       *slog.Logger
	rates        requestLimits
	httpServer   *http.Server
}

// NewServer 创建控制面服务器实例。
func NewServer(cfg config.ControlPlane, db *store.DB, tokenService *auth.TokenService, logger *slog.Logger) *Server {
	return &Server{
		store:        db,
		tokenService: tokenService,
		cfg:          cfg,
		logger:       logger,
	}
}

// routes 注册所有路由并应用中间件。
func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		_, _ = w.Write([]byte(contract.OpenAPI))
	})

	// 健康检查（无需认证）
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.store.Ping(ctx); err != nil {
			s.failure(w, r, err)
			return
		}
		sendJSON(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		var ready bool
		err := s.store.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM nodes n,projects p,tenants t,environment_templates et
			WHERE (n.id=$1 OR EXISTS(SELECT 1 FROM fleet_nodes f WHERE f.id=n.id AND f.token_hash IS NOT NULL AND f.enabled))
			AND NOT EXISTS(SELECT 1 FROM fleet_nodes f WHERE f.id=n.id AND f.maintenance)
			AND n.status='READY' AND n.last_heartbeat_at>$2 AND p.id=$3 AND p.tenant_id=$4 AND t.id=p.tenant_id
			AND t.status='ACTIVE' AND p.status='ACTIVE' AND et.tenant_id=p.tenant_id AND et.project_id=p.id AND et.status='ACTIVE')`,
			s.cfg.AgentID, time.Now().Add(-s.cfg.NodeOfflineAfter), s.cfg.APIProjectID, s.cfg.APITenantID).Scan(&ready)
		if err != nil || !ready {
			writeError(w, r, 503, CodeRuntimeUnavailable, "waiting for project, template and agent", true)
			return
		}
		sendJSON(w, 200, map[string]string{"status": "ready"})
	})

	// OAuth2 token 端点（无需认证）
	mux.HandleFunc("POST /oauth2/token", s.issueToken)

	// Internal Agent API（agentAuthMiddleware 保护，agentHandler 自行做路径分发）
	mux.Handle("/internal/v1/agents/", s.agents())
	mux.HandleFunc("POST /internal/v1/agents/{node}/terminal/{id}", s.terminalExchange)

	// External API（authMiddleware 保护）
	extMux := http.NewServeMux()
	extMux.HandleFunc("GET /api/v1/overview", s.handleOverview)
	extMux.HandleFunc("GET /api/v1/projects/{projectId}/operations", s.handleOperations)
	extMux.HandleFunc("GET /api/v1/projects/{projectId}/quota", s.handleGetQuota)
	extMux.HandleFunc("GET /api/v1/projects/{projectId}/environment-templates", s.handleListTemplates)
	extMux.HandleFunc("POST /api/v1/projects/{projectId}/environments", s.write("CREATE_ENVIRONMENT"))
	extMux.HandleFunc("GET /api/v1/projects/{projectId}/environments", s.handleListEnvironments)
	extMux.HandleFunc("GET /api/v1/environments/{environmentId}", s.handleGetEnvironment)
	extMux.HandleFunc("PATCH /api/v1/environments/{environmentId}", s.write("UPDATE_ENVIRONMENT"))
	extMux.HandleFunc("DELETE /api/v1/environments/{environmentId}", s.write("DELETE_ENVIRONMENT"))
	extMux.HandleFunc("POST /api/v1/environments/{environmentId}/actions/start", s.write("START_ENVIRONMENT"))
	extMux.HandleFunc("POST /api/v1/environments/{environmentId}/actions/clone", s.write("CLONE_ENVIRONMENT"))
	extMux.HandleFunc("POST /api/v1/environments/{environmentId}/actions/stop", s.write("STOP_ENVIRONMENT"))
	extMux.HandleFunc("POST /api/v1/environments/{environmentId}/actions/restart", s.write("RESTART_ENVIRONMENT"))
	extMux.HandleFunc("POST /api/v1/environments/{environmentId}/actions/reinstall", s.write("REINSTALL_ENVIRONMENT"))
	extMux.HandleFunc("POST /api/v1/environments/{environmentId}/actions/ports", s.write("PORTS_ENVIRONMENT"))
	extMux.HandleFunc("POST /api/v1/operations/{operationId}/actions/retry", s.write("RETRY"))
	extMux.HandleFunc("GET /api/v1/operations/{operationId}", s.handleGetOperation)
	extMux.HandleFunc("GET /api/v1/environments/{environmentId}/events", s.handleGetEvents)
	extMux.HandleFunc("GET /api/v1/environments/{environmentId}/logs", s.handleLogs)
	s.mountAdmin(extMux)
	s.mountUpdates(extMux)
	s.mountWorkspace(extMux)
	extMux.HandleFunc("POST /api/v1/admin/terminal/{id}", s.terminalExchange)
	s.mountFleet(extMux)
	s.mountCommerce(extMux, mux)
	s.mountTools(extMux)
	mux.Handle("/api/v1/", chain(extMux, authMiddleware(s.tokenService), s.checkClient))
	s.mountConsole(mux, extMux)

	// 全局中间件：请求 ID + 日志
	return chain(mux, requestIDMiddleware, loggingMiddleware(s.logger))
}

// Start 启动 HTTP 服务器，阻塞直到 ctx 被取消或服务器出错。
func (s *Server) Start(ctx context.Context) error {
	ingress, err := readIngress(s.cfg.AllowPublicPorts)
	if err != nil {
		return err
	}
	s.ingress = ingress
	s.httpServer = &http.Server{
		Addr:              s.cfg.HTTPAddr,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
		Handler: s.routes(),
	}

	errCh := make(chan error, 2)
	if ingress.addr != "" {
		https := s.ingressServer()
		defer https.Close()
		go func() {
			if err := https.ListenAndServeTLS("", ""); err != nil && err != http.ErrServerClosed {
				errCh <- err
			}
		}()
	}
	go func() {
		if err := s.httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-errCh:
		return err
	}
}

// Shutdown 优雅关闭 HTTP 服务器。
func (s *Server) Shutdown(ctx context.Context) error {
	if s.httpServer == nil {
		return nil
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.httpServer.Shutdown(shutdownCtx)
}
