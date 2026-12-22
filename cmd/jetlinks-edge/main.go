// Package main 是 JetLinks Edge 边缘网关的入口程序。
//
// 边缘网关主要职责：
//  1. 通过南向驱动（南向插件）从现场设备采集数据（Modbus TCP / OPC UA）
//  2. 通过北向上送（北向应用）把数据推送到 JetLinks 或通用 MQTT Broker
//  3. 接收来自平台的控制指令并下发到南向设备
//  4. 提供 Web 管理界面配置南向连接、采集组、点位、北向应用和插件
//
// 设计原则：
//   - 协议无关：所有南向驱动实现统一的 SouthDriver 接口
//   - 平台无关：所有北向应用实现统一的 NorthApp 接口
//   - 配置驱动：南向连接、采集组、点位、北向应用全部从数据库加载，运行时可热更新
//   - 单二进制：所有功能打包为单个可执行文件，零外部运行时依赖（除 SQLite）
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jhzhang09/jetlinks-edge/internal/auth"
	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/driver/modbus"
	"github.com/jhzhang09/jetlinks-edge/internal/driver/opcua"
	"github.com/jhzhang09/jetlinks-edge/internal/externalplugin"
	"github.com/jhzhang09/jetlinks-edge/internal/logger"
	"github.com/jhzhang09/jetlinks-edge/internal/northbound/jetlinksmqtt"
	"github.com/jhzhang09/jetlinks-edge/internal/northbound/mqtt"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
	"github.com/jhzhang09/jetlinks-edge/internal/web"
	"go.uber.org/zap"
)

// version 由编译时通过 -ldflags "-X main.version=xxx" 注入。
// 本地开发时默认 "dev"，CI/Release 构建时自动从 git tag 取值。
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "restore" {
		if err := runRestoreCLI(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "restore failed: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "rekey" {
		if err := runRekeyCLI(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "rekey failed: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	cfgFile := flag.String("c", "config.yaml", "配置文件路径")
	showVersion := flag.Bool("v", false, "打印版本号并退出")
	flag.Parse()

	if *showVersion {
		fmt.Printf("jetlinks-edge %s\n", version)
		os.Exit(0)
	}

	// 1. 加载配置
	cfg, err := config.Load(*cfgFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config failed: %v\n", err)
		os.Exit(1)
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "invalid config: %v\n", err)
		os.Exit(1)
	}

	// 2. 初始化日志
	if err := logger.InitWithOptions(logger.Options{
		Level:      cfg.Log.Level,
		Output:     cfg.Log.Output,
		Format:     cfg.Log.Format,
		MaxSizeMB:  cfg.Log.MaxSizeMB,
		MaxBackups: cfg.Log.MaxBackups,
		MaxAgeDays: cfg.Log.MaxAgeDays,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "init logger failed: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		logger.Sync()
		_ = logger.Close()
	}()

	zap.L().Info("jetlinks-edge starting",
		zap.String("version", version),
		zap.String("config", *cfgFile),
		zap.String("webAddr", cfg.Web.Addr),
	)
	if cfg.Web.JWTSecret == "jetlinks-edge-default-secret-change-me" ||
		cfg.Web.DefaultPassword == "admin123" {
		zap.L().Warn("default web credentials are enabled; change them before production use")
	}

	// 3. 初始化存储与鉴权服务
	st, err := store.New(cfg.Storage)
	if err != nil {
		zap.L().Fatal("init store failed", zap.Error(err))
	}
	if err := st.Migrate(); err != nil {
		zap.L().Fatal("migrate store failed", zap.Error(err))
	}
	st.SetAuditPolicy(cfg.Web.AuditRetention, cfg.Web.AuditMaxRows)
	st.SetBackupPolicy(cfg.Storage.BackupInterval, cfg.Storage.BackupMaxKeep)
	stopBackupScheduler := st.StartBackupScheduler(context.Background())
	defer stopBackupScheduler()
	if err := st.SeedDefaultUser(cfg.Web.DefaultUser, cfg.Web.DefaultPassword); err != nil {
		zap.L().Fatal("seed default user failed", zap.Error(err))
	}
	authSvc := auth.NewService(st, cfg.Web.JWTSecret, cfg.Web.TokenTTL, cfg.Web.Production)

	// 4. 构建核心调度器
	driverRegistry := core.NewDriverRegistry()
	// 注册内置南向驱动，后续插件继续通过注册表扩展。
	modbus.Register(driverRegistry)
	modbus.RegisterRTU(driverRegistry)
	opcua.Register(driverRegistry)

	northRegistry := core.NewNorthRegistry()
	// 注册内置北向应用。
	jetlinksmqtt.Register(northRegistry)
	mqtt.Register(northRegistry)

	var pluginManager *externalplugin.Manager
	if cfg.Plugins.Enabled {
		pluginManager = externalplugin.NewManager(cfg.Plugins.Directory, driverRegistry, northRegistry)
		if _, err := pluginManager.Reload(); err != nil {
			zap.L().Error("some external plugins failed to load", zap.Error(err))
		}
		for name, message := range pluginManager.Errors() {
			zap.L().Error("external plugin failed to load",
				zap.String("manifest", name),
				zap.String("error", message))
		}
	}

	runner := core.NewRunner(driverRegistry, northRegistry, st, core.RunnerOptions{
		MaxConcurrency:   cfg.Collector.MaxConcurrency,
		ReadTimeout:      cfg.Collector.ReadTimeout,
		WriteTimeout:     cfg.Collector.WriteTimeout,
		ReconnectDelay:   cfg.Collector.ReconnectDelay,
		QueueDir:         cfg.Storage.QueueDir,
		MaxQueueBytes:    cfg.Storage.MaxQueueBytes,
		PacketTraceSize:  cfg.Collector.PacketTraceSize,
		HistoryEnabled:   cfg.Collector.HistoryEnabled,
		HistoryInterval:  cfg.Collector.HistoryInterval,
		HistoryRetention: cfg.Collector.HistoryRetention,
	})

	// 5. 启动核心：加载北向应用、南向连接和采集组，并挂载本地告警和规则引擎
	alarmManager := core.NewAlarmManager(st, runner.EventBus())
	alarmManager.SetRetention(cfg.Collector.AlarmRetention)
	if err := alarmManager.Start(context.Background()); err != nil {
		zap.L().Warn("start alarm manager failed", zap.Error(err))
	}
	ruleEngine := core.NewRuleEngine(st, runner, alarmManager, runner.EventBus())
	if err := ruleEngine.Start(context.Background()); err != nil {
		zap.L().Warn("start rule engine failed", zap.Error(err))
	}

	if err := runner.Start(context.Background()); err != nil {
		zap.L().Fatal("runner start failed", zap.Error(err))
	}
	pluginWatchCtx, stopPluginWatch := context.WithCancel(context.Background())
	defer stopPluginWatch()
	if pluginManager != nil {
		err := pluginManager.Watch(pluginWatchCtx, func(changes externalplugin.ChangeSet) error {
			return runner.ReconcileExtensionTypes(
				pluginWatchCtx,
				changes.DriverTypes,
				changes.NorthTypes,
				changes.RemovedDriverTypes,
				changes.RemovedNorthTypes,
			)
		}, func(err error) {
			zap.L().Error("external plugin hot reload failed", zap.Error(err))
		})
		if err != nil {
			zap.L().Error("watch external plugins failed", zap.Error(err))
		}
	}

	// 6. 启动 Web 管理服务
	webServer := web.NewWithOptions(cfg, st, runner, pluginManager, web.ServerOptions{
		Version: version,
		Auth:    authSvc,
		Alarms:  alarmManager,
		Rules:   ruleEngine,
	})
	go func() {
		if err := webServer.Start(cfg.Web.Addr); err != nil && !errors.Is(err, http.ErrServerClosed) {
			zap.L().Fatal("web server failed", zap.Error(err))
		}
	}()

	webScheme := "http"
	if cfg.Web.TLSCert != "" && cfg.Web.TLSKey != "" {
		webScheme = "https"
	}
	zap.L().Info("jetlinks-edge started",
		zap.String("web", webScheme+"://"+cfg.Web.Addr),
	)

	// 7. 等待退出信号
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	zap.L().Info("shutting down...")
	stopPluginWatch()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	webServer.Shutdown(ctx)
	ruleEngine.Stop()
	alarmManager.Stop()
	runner.Stop()
	if pluginManager != nil {
		pluginManager.Close()
	}
	if err := st.Close(); err != nil {
		zap.L().Warn("close store failed", zap.Error(err))
	}
}

func runRestoreCLI(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	cfgFile := fs.String("c", "config.yaml", "配置文件路径")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: jetlinks-edge restore [-c config.yaml] <backup-file.db>")
	}
	backupPath := fs.Arg(0)

	cfg, err := config.Load(*cfgFile)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if cfg.Storage.Driver != "" && cfg.Storage.Driver != "sqlite" {
		return fmt.Errorf("offline restore is only supported for sqlite storage (got %q)", cfg.Storage.Driver)
	}
	preCopy, err := store.RestoreSQLiteFile(cfg.Storage.DSN, backupPath)
	if err != nil {
		return err
	}
	fmt.Printf("Restored %s -> %s\n", backupPath, cfg.Storage.DSN)
	if preCopy != "" {
		fmt.Printf("Pre-restore safety copy saved to %s\n", preCopy)
	}
	return nil
}

func runRekeyCLI(args []string) error {
	fs := flag.NewFlagSet("rekey", flag.ContinueOnError)
	cfgFile := fs.String("c", "config.yaml", "配置文件路径")
	newKey := fs.String("new-key", os.Getenv("JETLINKS_EDGE_NEW_ENCRYPTION_KEY"), "新加密主密钥（至少 16 字符；也可通过 JETLINKS_EDGE_NEW_ENCRYPTION_KEY 传入）")
	decrypt := fs.Bool("decrypt", false, "将密文配置字段解密回明文（与 -new-key 互斥）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: jetlinks-edge rekey [-c config.yaml] (-new-key <key> | JETLINKS_EDGE_NEW_ENCRYPTION_KEY=<key> | -decrypt)")
	}
	trimmedNew := strings.TrimSpace(*newKey)
	if *decrypt && trimmedNew != "" {
		return errors.New("-decrypt and -new-key cannot be used together")
	}
	if !*decrypt && trimmedNew == "" {
		return errors.New("usage: jetlinks-edge rekey [-c config.yaml] (-new-key <key> | JETLINKS_EDGE_NEW_ENCRYPTION_KEY=<key> | -decrypt)")
	}
	targetKey := *newKey
	if *decrypt {
		targetKey = ""
	}

	cfg, err := config.Load(*cfgFile)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	st, err := store.New(cfg.Storage)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { _ = st.Close() }()

	res, err := st.Rekey(context.Background(), targetKey)
	if err != nil {
		return err
	}
	fmt.Printf("Rekey complete: connections=%d northApps=%d groups=%d\n", res.Connections, res.NorthApps, res.Groups)
	if *decrypt {
		fmt.Println("Reminder: clear storage.encryption_key (or JETLINKS_EDGE_STORAGE_ENCRYPTION_KEY) before starting the service.")
	} else {
		fmt.Println("Reminder: update storage.encryption_key (or JETLINKS_EDGE_STORAGE_ENCRYPTION_KEY) to the new key before starting the service.")
	}
	return nil
}
