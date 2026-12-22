// Package web 提供边缘网关的 HTTP 管理 API。
//
// 路由（统一前缀 /api/v1）：
//
//	POST   /auth/login                    登录获取 JWT
//	GET    /drivers                       列出南向驱动
//	GET    /north-apps                    列出北向应用
//
//	GET    /groups                        列出采集组
//	POST   /groups                        新建采集组
//	GET    /groups/:id                    采集组详情
//	PUT    /groups/:id                    更新采集组
//	DELETE /groups/:id                    删除采集组
//	POST   /groups/:id/reload             热重启采集
//
//	GET    /groups/:id/tags               列出点位
//	POST   /groups/:id/tags               新建点位
//	PUT    /tags/:id                      更新点位
//	DELETE /tags/:id                      删除点位
//	POST   /tags/:id/read                 主动读
//	POST   /tags/:id/write                主动写
//
//	GET    /status                        运行时状态
package web

import (
	"context"
	"crypto/tls"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/jhzhang09/jetlinks-edge/internal/auth"
	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/externalplugin"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
	"github.com/jhzhang09/jetlinks-edge/internal/web/handler"
	"github.com/jhzhang09/jetlinks-edge/internal/web/middleware"
	webassets "github.com/jhzhang09/jetlinks-edge/web"
)

// Server HTTP 服务。
type Server struct {
	cfg    *config.Config
	store  *store.Store
	runner *core.Runner
	engine *gin.Engine
	server *http.Server
}

// ServerOptions 定义可选运行时依赖（保留 New 兼容签名）。
type ServerOptions struct {
	Version string
	Auth    *auth.Service
	Alarms  *core.AlarmManager
	Rules   *core.RuleEngine
}

// New 创建 Web 服务。
func New(cfg *config.Config, st *store.Store, runner *core.Runner, plugins *externalplugin.Manager, authSvc ...*auth.Service) *Server {
	var a *auth.Service
	if len(authSvc) > 0 {
		a = authSvc[0]
	}
	return NewWithOptions(cfg, st, runner, plugins, ServerOptions{Auth: a})
}

// NewWithOptions 使用完整扩展组件（告警管理器、本地规则引擎）创建 Web 服务。
func NewWithOptions(cfg *config.Config, st *store.Store, runner *core.Runner, plugins *externalplugin.Manager, opts ServerOptions) *Server {
	st.SetAuthConfig(cfg.Web.JWTSecret, cfg.Web.TokenTTL)
	authService := opts.Auth
	if authService == nil {
		authService = auth.NewService(st, cfg.Web.JWTSecret, cfg.Web.TokenTTL, cfg.Web.Production)
	}

	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	trustedProxies := cfg.Web.TrustedProxies
	if len(trustedProxies) == 0 {
		trustedProxies = nil
	}
	if err := r.SetTrustedProxies(trustedProxies); err != nil {
		zap.L().Error("configure trusted proxies failed; forwarded client IP headers are disabled", zap.Error(err))
		_ = r.SetTrustedProxies(nil)
	}
	r.Use(gin.Recovery())
	r.Use(middleware.SecurityHeaders())
	r.Use(middleware.ZapLogger(zap.L()))
	if !cfg.Web.Production {
		r.Use(cors.New(cors.Config{
			AllowOrigins:     []string{"*"},
			AllowMethods:     []string{"GET", "POST", "PUT", "DELETE", "OPTIONS", "PATCH"},
			AllowHeaders:     []string{"Authorization", "Content-Type"},
			ExposeHeaders:    []string{"Content-Length", "Authorization"},
			AllowCredentials: false,
			MaxAge:           12 * time.Hour,
		}))
	} else if len(cfg.Web.AllowedOrigins) > 0 {
		r.Use(cors.New(cors.Config{
			AllowOrigins:     cfg.Web.AllowedOrigins,
			AllowMethods:     []string{"GET", "POST", "PUT", "DELETE", "OPTIONS", "PATCH"},
			AllowHeaders:     []string{"Authorization", "Content-Type"},
			ExposeHeaders:    []string{"Content-Length", "Authorization"},
			AllowCredentials: false,
			MaxAge:           12 * time.Hour,
		}))
	}

	// 创建 handler
	authH := handler.NewAuthHandler(authService, cfg)
	userH := handler.NewUserHandler(st, cfg.Web.Production)
	driverH := handler.NewDriverHandler(runner)
	northAppH := handler.NewNorthAppHandler(runner)
	groupH := handler.NewGroupHandler(runner, st)
	bindingH := handler.NewBindingHandler(runner, st)
	tagH := handler.NewTagHandler(runner, st)
	templateH := handler.NewTemplateHandler(runner, st)
	configIOH := handler.NewConfigIOHandler(runner, st, opts.Rules)
	alarmH := handler.NewAlarmHandler(opts.Alarms, st)
	ruleH := handler.NewRuleHandler(opts.Rules, runner, st)
	streamH := handler.NewStreamHandlerWithAuth(runner, authService)
	metricsH := handler.NewMetricsHandler(runner, st, opts.Alarms, opts.Rules)
	auditH := handler.NewAuditHandler(st)
	historyH := handler.NewHistoryHandler(st)
	statusH := handler.NewStatusHandlerWithVersion(runner, st, opts.Version)
	connectionH := handler.NewConnectionHandler(runner, st)
	diagnosticsH := handler.NewDiagnosticsHandler(opts.Version, runner, st, plugins, opts.Alarms, opts.Rules)
	backupH := handler.NewBackupHandler(st, runner, opts.Rules)
	var pluginH *handler.PluginHandler
	if plugins != nil {
		pluginH = handler.NewPluginHandler(plugins, runner)
		pluginH.SetAllowUpload(cfg.Plugins.AllowUpload)
	}

	// 路由
	api := r.Group("/api/v1")
	{
		// 公共
		api.POST("/auth/login", middleware.LoginRateLimit(10, time.Minute), authH.Login)
		// SSE 实时流：通过一次性 ticket 参数鉴权，避免把 JWT 放进 URL。
		api.GET("/stream/values", streamH.StreamValues)

		// 需要鉴权
		authGroup := api.Group("")
		authGroup.Use(middleware.JWTAuth(authService))
		authGroup.Use(middleware.AuditMutations(func(entry *core.AuditEntry) error {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			return st.InsertAudit(ctx, entry)
		}))
		{
			authGroup.GET("/auth/me", authH.Me)
			authGroup.POST("/auth/password", authH.ChangePassword)
			authGroup.POST("/auth/logout", authH.Logout)

			// 用户管理（仅管理员）
			authGroup.GET("/users", middleware.RequireRole("admin"), userH.List)
			authGroup.POST("/users", middleware.RequireRole("admin"), userH.Create)
			authGroup.PUT("/users/:id", middleware.RequireRole("admin"), userH.Update)
			authGroup.DELETE("/users/:id", middleware.RequireRole("admin"), userH.Delete)

			authGroup.GET("/drivers", driverH.ListDrivers)
			authGroup.GET("/extensions/drivers", driverH.ListDriverExtensions)
			authGroup.GET("/extensions/north-apps", driverH.ListNorthExtensions)
			if pluginH != nil {
				authGroup.GET("/plugins", pluginH.List)
				authGroup.POST("/plugins/reload", middleware.RequireRole("admin"), pluginH.Reload)
				authGroup.POST("/plugins/upload", middleware.RequireRole("admin"), pluginH.Upload)
				authGroup.DELETE("/plugins/:manifest", middleware.RequireRole("admin"), pluginH.Delete)
			}

			// 物理连接通道：独立 CRUD、连通性测试、报文抓包与节点浏览
			authGroup.GET("/connections", connectionH.List)
			authGroup.GET("/connections/:id", connectionH.Get)
			authGroup.POST("/connections", middleware.RequireRole("admin"), connectionH.Create)
			authGroup.POST("/connections/test", middleware.RequireRole("admin"), connectionH.Test)
			authGroup.PUT("/connections/:id", middleware.RequireRole("admin"), connectionH.Update)
			authGroup.DELETE("/connections/:id", middleware.RequireRole("admin"), connectionH.Delete)
			authGroup.GET("/connections/drivers", connectionH.Drivers)
			authGroup.GET("/connections/:id/trace", connectionH.GetTrace)
			authGroup.POST("/connections/:id/trace", middleware.RequireRole("admin"), connectionH.ToggleTrace)
			authGroup.DELETE("/connections/:id/trace", middleware.RequireRole("admin"), connectionH.ClearTrace)
			authGroup.GET("/connections/:id/browse", connectionH.Browse)

			// 北向应用：独立 CRUD
			authGroup.GET("/north-apps", northAppH.List)
			authGroup.GET("/north-apps/:id", northAppH.Get)
			authGroup.POST("/north-apps", middleware.RequireRole("admin"), northAppH.Create)
			authGroup.PUT("/north-apps/:id", middleware.RequireRole("admin"), northAppH.Update)
			authGroup.DELETE("/north-apps/:id", middleware.RequireRole("admin"), northAppH.Delete)
			authGroup.POST("/north-apps/:id/reload", middleware.RequireRole("admin"), northAppH.Reload)
			authGroup.GET("/north-apps/:id/queue", northAppH.InspectQueue)
			authGroup.POST("/north-apps/:id/queue/flush", middleware.RequireRole("admin"), northAppH.FlushQueue)
			authGroup.DELETE("/north-apps/:id/queue", middleware.RequireRole("admin"), northAppH.ClearQueue)

			authGroup.GET("/groups", groupH.List)
			authGroup.POST("/groups", middleware.RequireRole("admin"), groupH.Create)
			authGroup.GET("/groups/:id", groupH.Get)
			authGroup.PUT("/groups/:id", middleware.RequireRole("admin"), groupH.Update)
			authGroup.DELETE("/groups/:id", middleware.RequireRole("admin"), groupH.Delete)
			authGroup.POST("/groups/:id/reload", middleware.RequireRole("admin"), groupH.Reload)
			authGroup.GET("/groups/:id/opcua/browse", groupH.BrowseOPCUA)
			authGroup.POST("/groups/:id/save-template", middleware.RequireRole("admin"), templateH.SaveFromGroup)

			authGroup.GET("/bindings", bindingH.List)
			authGroup.POST("/bindings", middleware.RequireRole("admin"), bindingH.Create)
			authGroup.PUT("/bindings/:groupId/:northAppId", middleware.RequireRole("admin"), bindingH.Update)
			authGroup.DELETE("/bindings/:groupId/:northAppId", middleware.RequireRole("admin"), bindingH.Delete)

			authGroup.GET("/groups/:id/tags", tagH.ListByGroup)
			authGroup.POST("/groups/:id/tags", middleware.RequireRole("admin"), tagH.Create)
			authGroup.POST("/groups/:id/tags/batch", middleware.RequireRole("admin"), tagH.Batch)
			authGroup.POST("/groups/:id/tags/import", middleware.RequireRole("admin"), tagH.Import)
			authGroup.GET("/groups/:id/tags/export", tagH.Export)
			authGroup.PUT("/tags/:id", middleware.RequireRole("admin"), tagH.Update)
			authGroup.DELETE("/tags/:id", middleware.RequireRole("admin"), tagH.Delete)
			authGroup.POST("/tags/:id/read", tagH.Read)
			authGroup.POST("/tags/:id/write", middleware.RequireRole("admin"), tagH.Write)
			authGroup.GET("/groups/:id/values", tagH.LastValues)
			authGroup.GET("/groups/:id/history", historyH.ListByGroup)
			authGroup.GET("/groups/:id/history/export", historyH.ExportByGroup)
			authGroup.GET("/audit", middleware.RequireRole("admin"), auditH.List)

			// 设备模板
			authGroup.GET("/templates", templateH.List)
			authGroup.GET("/templates/:id", templateH.Get)
			authGroup.POST("/templates", middleware.RequireRole("admin"), templateH.Create)
			authGroup.PUT("/templates/:id", middleware.RequireRole("admin"), templateH.Update)
			authGroup.DELETE("/templates/:id", middleware.RequireRole("admin"), templateH.Delete)
			authGroup.POST("/templates/:id/apply", middleware.RequireRole("admin"), templateH.Apply)

			// 配置整包导出/导入与离线诊断支持包
			authGroup.GET("/config/export", middleware.RequireRole("admin"), configIOH.Export)
			authGroup.POST("/config/import", middleware.RequireRole("admin"), configIOH.Import)
			authGroup.GET("/diagnostics/bundle", middleware.RequireRole("admin"), diagnosticsH.Bundle)
			authGroup.GET("/storage/backups", middleware.RequireRole("admin"), backupH.List)
			authGroup.POST("/storage/backups", middleware.RequireRole("admin"), backupH.Create)
			authGroup.POST("/storage/backups/upload", middleware.RequireRole("admin"), backupH.Upload)
			authGroup.POST("/storage/backups/:name/restore", middleware.RequireRole("admin"), backupH.Restore)
			authGroup.GET("/storage/backups/:name", middleware.RequireRole("admin"), backupH.Download)
			authGroup.DELETE("/storage/backups/:name", middleware.RequireRole("admin"), backupH.Delete)

			// 持久化告警与本地联动规则引擎
			authGroup.GET("/alarms", alarmH.List)
			authGroup.POST("/alarms/:id/ack", middleware.RequireRole("admin"), alarmH.Ack)
			authGroup.POST("/alarms/:id/resolve", middleware.RequireRole("admin"), alarmH.Resolve)

			authGroup.GET("/rules", ruleH.List)
			authGroup.GET("/rules/runtime", ruleH.Runtime)
			authGroup.GET("/rules/:id", ruleH.Get)
			authGroup.POST("/rules", middleware.RequireRole("admin"), ruleH.Create)
			authGroup.PUT("/rules/:id", middleware.RequireRole("admin"), ruleH.Update)
			authGroup.DELETE("/rules/:id", middleware.RequireRole("admin"), ruleH.Delete)
			authGroup.POST("/rules/:id/test", middleware.RequireRole("admin"), ruleH.Test)

			// SSE Ticket
			authGroup.POST("/stream/ticket", streamH.IssueTicket)

			authGroup.GET("/status", statusH.Status)
			authGroup.GET("/operations", statusH.Operations)
		}
	}

	// Prometheus metrics。默认 open，可用 web.metrics_mode 收成 localhost、private 或 auth。
	r.GET("/metrics", middleware.MetricsAccess(cfg.Web.MetricsMode, middleware.JWTAuth(authService)), metricsH.Metrics)

	// 健康检查
	r.GET("/healthz", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := st.Ping(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable", "component": "storage"})
			return
		}
		if !runner.Ready() {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable", "component": "runtime"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	// 静态前端提供逻辑
	if cfg.Web.StaticDir != "" {
		// 1. 开发模式：使用外部磁盘路径提供静态文件
		abs, _ := filepath.Abs(cfg.Web.StaticDir)
		if _, err := os.Stat(abs); err == nil {
			r.Static("/assets", filepath.Join(abs, "assets"))
			r.StaticFile("/", filepath.Join(abs, "index.html"))
			r.StaticFile("/index.html", filepath.Join(abs, "index.html"))
			r.NoRoute(func(c *gin.Context) {
				// SPA 兜底
				if strings.HasPrefix(c.Request.URL.Path, "/api") {
					c.JSON(404, gin.H{"error": "not found"})
					return
				}
				c.File(filepath.Join(abs, "index.html"))
			})
		}
	} else {
		// 2. 生产模式：使用 embed 嵌入的静态资源提供服务（最佳实践）
		assetsFS, err := fs.Sub(webassets.DistFS, "dist/assets")
		if err == nil {
			// 将 /assets 静态路由映射到嵌入文件系统的 dist/assets 子目录
			r.StaticFS("/assets", http.FS(assetsFS))
		}

		// 统一处理 index.html 的提供，直接读取其字节流输出，防止 http.FileServer 产生 URL 美化重定向循环
		serveIndex := func(c *gin.Context) {
			data, err := fs.ReadFile(webassets.DistFS, "dist/index.html")
			if err != nil {
				c.String(http.StatusServiceUnavailable, "frontend assets not built; run make web")
				return
			}
			c.Data(http.StatusOK, "text/html; charset=utf-8", data)
		}

		// 挂载首页路由
		r.GET("/", serveIndex)
		r.GET("/index.html", serveIndex)

		// 针对单页应用 (SPA) 进行 NoRoute 兜底处理
		r.NoRoute(func(c *gin.Context) {
			if strings.HasPrefix(c.Request.URL.Path, "/api") {
				c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
				return
			}
			serveIndex(c)
		})
	}

	return &Server{
		cfg:    cfg,
		store:  st,
		runner: runner,
		engine: r,
	}
}

// Engine 暴露 gin engine（用于测试）。
func (s *Server) Engine() *gin.Engine { return s.engine }

// Start 启动 HTTP/HTTPS 服务。
func (s *Server) Start(addr string) error {
	s.server = &http.Server{
		Addr:              addr,
		Handler:           s.engine,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	if s.cfg != nil && s.cfg.Web.TLSCert != "" && s.cfg.Web.TLSKey != "" {
		s.server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		zap.L().Info("web server listening", zap.String("addr", addr), zap.String("scheme", "https"))
		return s.server.ListenAndServeTLS(s.cfg.Web.TLSCert, s.cfg.Web.TLSKey)
	}
	zap.L().Info("web server listening", zap.String("addr", addr), zap.String("scheme", "http"))
	return s.server.ListenAndServe()
}

// Shutdown 优雅关闭。
func (s *Server) Shutdown(ctx context.Context) {
	if s.server == nil {
		return
	}
	_ = s.server.Shutdown(ctx)
}
