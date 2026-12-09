package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/chinayin/gox/cli"
	clicobra "github.com/chinayin/gox/cli/cobra"
	goxlog "github.com/chinayin/gox/log"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cobra"

	"github.com/chinayin/agentbox-serve/internal/a2abridge"
	"github.com/chinayin/agentbox-serve/internal/httpapi"
	"github.com/chinayin/agentbox-serve/internal/reqctx"
	"github.com/chinayin/agentbox-serve/internal/runner"
)

const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 15 * time.Second
	mcpPath           = "/mcp"
)

var runCmd = &cobra.Command{
	Use:   "run",
	Short: "启动 HTTP / SSE / WebSocket 与标准 A2A 服务",
	RunE:  runServer,
}

func init() {
	rootCmd.AddCommand(runCmd)
}

func runServer(cmd *cobra.Command, _ []string) error {
	cfg, err := loadConfig(configPath)
	if err != nil {
		return err
	}

	logger, err := initLogging(cfg.Log)
	if err != nil {
		return err
	}
	defer func() { _ = logger.Close() }()

	printStartupBanner(cmd, cfg)

	engine := buildEngine(cfg)
	srv := &http.Server{
		Addr:              cfg.Server.HTTP,
		Handler:           engine,
		ReadHeaderTimeout: readHeaderTimeout,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		slog.Info("agentbox-serve: listening", "addr", cfg.Server.HTTP, "agent", cfg.Agent.Name)
		if serveErr := srv.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	select {
	case serveErr := <-errCh:
		return fmt.Errorf("server: listen failed: %w", serveErr)
	case <-ctx.Done():
		slog.Info("agentbox-serve: shutting down gracefully")
		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		return srv.Shutdown(shutCtx)
	}
}

func initLogging(cfg LogConfig) (*goxlog.Logger, error) {
	logger, err := goxlog.New(goxlog.Options{
		Level:     cfg.Level,
		Format:    cfg.Format,
		Output:    cfg.Output,
		AddCaller: false,
	})
	if err != nil {
		return nil, fmt.Errorf("log: init failed: %w", err)
	}
	// 入口唯一一次安装 slog 默认处理器，挂载 ContextHandler 以自动附加 request_id / trace_id。
	slog.SetDefault(slog.New(reqctx.ContextHandler{Handler: logger.Handler()}))
	httpapi.ConfigureGinLogging()
	return logger, nil
}

func printStartupBanner(cmd *cobra.Command, cfg AppConfig) {
	adapter := clicobra.NewAdapter(cmd)
	startup := cli.NewStartupWithAdapter(adapter).
		AutoAddFlags("help", "version").
		AddSection(
			cli.NewSection("Agent").
				Add("Name", cfg.Agent.Name).
				Add("WorkDir", cfg.Agent.WorkDir).
				Add("MaxConcurrency", cfg.Agent.MaxConcurrency).
				Add("MaxHops", cfg.A2A.MaxHops).
				Add("AuthEnabled", cfg.Server.Token != "").
				Add("MultiUser", cfg.multiUser()),
		).
		AddEndpoint("HTTP", cfg.Server.HTTP).
		AddEndpoint("AgentCard", cfg.Server.PublicURL+a2asrv.WellKnownAgentCardPath).
		AddEndpoint("A2A REST", cfg.Server.PublicURL+"/a2a").
		AddEndpoint("A2A JSON-RPC", cfg.Server.PublicURL+"/a2a/rpc")
	if !cfg.multiUser() {
		startup.AddEndpoint("WebSocket", cfg.Server.PublicURL+"/v1/ws")
	}
	if len(cfg.A2A.Peers) > 0 {
		startup.AddEndpoint("Delegate MCP", cfg.Server.PublicURL+mcpPath)
	}
	startup.Print()
}

// buildEngine 集中注册全部路由与中间件，便于一眼审查鉴权边界。
func buildEngine(cfg AppConfig) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	engine.RedirectTrailingSlash = false
	engine.RedirectFixedPath = false
	engine.HandleMethodNotAllowed = true

	engine.Use(
		httpapi.Recovery(),
		httpapi.RequestID(),
		httpapi.AccessLog("/health/live", "/health/ready", "/healthz"),
	)

	claudeRunner := runner.NewClaudeRunner(cfg.runnerOptions())
	runStore := runner.NewRunStore(0)

	healthHandler := httpapi.NewHealthHandler(cfg.Agent.Name, version)
	runsHandler := httpapi.NewRunsHandler(cfg.Agent.Name, claudeRunner, runStore)

	// 公开探针（无需鉴权）
	engine.GET("/health/live", healthHandler.HandleHealth)
	engine.GET("/health/ready", healthHandler.HandleHealth)
	engine.GET("/healthz", healthHandler.HandleHealth)

	// 受 BearerAuth 与 HopGuard 保护的业务端点
	protected := engine.Group("", httpapi.BearerAuth(cfg.Server.Token), httpapi.HopGuard(cfg.A2A.MaxHops))
	protected.POST("/v1/runs", runsHandler.HandleCreate)
	protected.GET("/v1/runs/:id", runsHandler.HandleGet)
	protected.POST("/v1/runs/:id/cancel", runsHandler.HandleCancel)

	registerA2ARoutes(engine, protected, cfg, claudeRunner)

	// WebSocket 是没有单次超时与预算的长驻进程，多用户模式下不提供。
	if !cfg.multiUser() {
		protected.GET("/v1/ws", httpapi.NewWSHandler(claudeRunner).HandleConnect)
	}
	// 委派工具给本机的 Claude Code 用：凭运行密钥进入，不走服务令牌，也不经 HopGuard（跳数取自该次运行）。
	if len(cfg.A2A.Peers) > 0 {
		peers := a2abridge.NewCallClient(a2abridge.NewStaticDiscoverer(cfg.A2A.Peers, nil), nil)
		mcpHandler := httpapi.NewMCPHandler(cfg.Agent.Name, version, cfg.Server.Token, claudeRunner, peers)
		engine.POST(mcpPath, mcpHandler.HandlePost)
	}
	return engine
}

// registerA2ARoutes 注册 A2A 发现卡片与执行端点。多用户模式下调用方必须在请求头里给出用户，
// 否则执行器会以缺少用户为由让任务失败。
func registerA2ARoutes(engine *gin.Engine, protected *gin.RouterGroup, cfg AppConfig, claudeRunner *runner.ClaudeRunner) {
	card := a2abridge.BuildAgentCard(cfg.cardSpec())
	a2aExec := a2abridge.NewExecutor(cfg.Agent.Name, claudeRunner)
	a2aMux := buildA2AMux(a2asrv.NewHandler(a2aExec))

	engine.GET(a2asrv.WellKnownAgentCardPath, gin.WrapH(a2asrv.NewStaticAgentCardHandler(card)))
	protected.Any("/a2a/*path", gin.WrapH(a2aMux))
}

// buildA2AMux 将官方 JSON-RPC 绑定挂在 /a2a/rpc，将其余 /a2a/* 交给官方 HTTP+JSON REST 绑定。
func buildA2AMux(handler a2asrv.RequestHandler) http.Handler {
	rpcHandler := a2asrv.NewJSONRPCHandler(handler)
	restHandler := http.StripPrefix("/a2a", a2asrv.NewRESTHandler(handler))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a2a/rpc" {
			rpcHandler.ServeHTTP(w, r)
			return
		}
		restHandler.ServeHTTP(w, r)
	})
}
