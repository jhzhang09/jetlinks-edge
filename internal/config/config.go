// Package config 提供配置加载与默认值。
//
// 配置文件采用 YAML 格式（也支持 JSON）。所有配置项都可以通过环境变量覆盖，
// 环境变量命名规则：JETLINKS_EDGE_<SECTION>_<KEY>，例如 JETLINKS_EDGE_WEB_ADDR=0.0.0.0:7001。
package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// Config 是边缘网关的完整配置。
type Config struct {
	Web       WebConfig       `mapstructure:"web"`
	Log       LogConfig       `mapstructure:"log"`
	Storage   StorageConfig   `mapstructure:"storage"`
	Collector CollectorConfig `mapstructure:"collector"`
	Plugins   PluginConfig    `mapstructure:"plugins"`
}

// PluginConfig 外部进程插件配置。
type PluginConfig struct {
	Enabled     bool   `mapstructure:"enabled"`
	Directory   string `mapstructure:"directory"`
	AllowUpload bool   `mapstructure:"allow_upload"` // 是否允许通过 Web API 上传/卸载外部插件包
}

// WebConfig 管理界面相关配置。
type WebConfig struct {
	Addr            string        `mapstructure:"addr"`             // 监听地址，例如 0.0.0.0:7001
	Production      bool          `mapstructure:"production"`       // 生产模式下拒绝默认凭据
	JWTSecret       string        `mapstructure:"jwt_secret"`       // JWT 签名密钥
	TokenTTL        time.Duration `mapstructure:"token_ttl"`        // Token 有效期
	DefaultUser     string        `mapstructure:"default_user"`     // 首次启动创建的默认账号
	DefaultPassword string        `mapstructure:"default_password"` // 首次启动创建的默认密码
	StaticDir       string        `mapstructure:"static_dir"`       // 前端静态文件目录（生产模式嵌入二进制时为空）
	TrustedProxies  []string      `mapstructure:"trusted_proxies"`  // 可信反向代理 CIDR；留空时不信任转发来源
	AllowedOrigins  []string      `mapstructure:"allowed_origins"`  // 生产模式 CORS 白名单；留空仅允许同源访问
	MetricsMode     string        `mapstructure:"metrics_mode"`     // open / localhost / private / auth
	AuditRetention  time.Duration `mapstructure:"audit_retention"`  // 操作审计保留时长（0 表示不按时间裁剪）
	AuditMaxRows    int           `mapstructure:"audit_max_rows"`   // 操作审计最大保留条数（0 表示不限制）
	TLSCert         string        `mapstructure:"tls_cert"`         // 可选：TLS 证书路径（同时设置 tls_cert 与 tls_key 启用原生 HTTPS）
	TLSKey          string        `mapstructure:"tls_key"`          // 可选：TLS 私钥路径
}

// LogConfig 日志配置。
type LogConfig struct {
	Level      string `mapstructure:"level"`        // debug/info/warn/error
	Output     string `mapstructure:"output"`       // stdout/stderr/file:/path/to/file
	Format     string `mapstructure:"format"`       // console（默认）/ json
	MaxSizeMB  int    `mapstructure:"max_size_mb"`  // 文件日志单文件上限（MiB），0 表示不轮转
	MaxBackups int    `mapstructure:"max_backups"`  // 文件日志最多保留历史文件数，0 表示不按数量清理
	MaxAgeDays int    `mapstructure:"max_age_days"` // 文件日志最长保留天数，0 表示不按时间清理
}

// StorageConfig 存储配置。
type StorageConfig struct {
	Driver         string        `mapstructure:"driver"`          // sqlite / postgres
	DSN            string        `mapstructure:"dsn"`             // sqlite 文件路径或 postgres 连接串
	QueueDir       string        `mapstructure:"queue_dir"`       // 北向持久化断网缓存目录
	MaxQueueBytes  int64         `mapstructure:"max_queue_bytes"` // 单个北向应用离线队列磁盘上限
	BackupInterval time.Duration `mapstructure:"backup_interval"` // SQLite 自动快照备份间隔（0 表示关闭）
	BackupMaxKeep  int           `mapstructure:"backup_max_keep"` // 快照最多保留份数
	EncryptionKey  string        `mapstructure:"encryption_key"`  // 可选：静态密钥加密主口令（至少 16 位）
}

// CollectorConfig 采集器通用配置。
type CollectorConfig struct {
	MaxConcurrency   int           `mapstructure:"max_concurrency"`   // 最大并发采集任务数
	ReadTimeout      time.Duration `mapstructure:"read_timeout"`      // 单次读点位超时
	WriteTimeout     time.Duration `mapstructure:"write_timeout"`     // 单次写点位超时
	ReconnectDelay   time.Duration `mapstructure:"reconnect_delay"`   // 断线重连间隔
	PacketTraceSize  int           `mapstructure:"packet_trace_size"` // 每连接保留的报文抓包条数
	HistoryEnabled   bool          `mapstructure:"history_enabled"`   // 本地历史采样，默认关闭
	HistoryInterval  time.Duration `mapstructure:"history_interval"`  // 同一点位两次采样的最小间隔
	HistoryRetention time.Duration `mapstructure:"history_retention"` // 采样保留时长
	AlarmRetention   time.Duration `mapstructure:"alarm_retention"`   // 已解决历史告警保留时长（0 表示不自动清理）
}

// Load 从指定路径加载配置，配置不存在时使用默认值。
func Load(path string) (*Config, error) {
	v := viper.New()
	v.SetConfigFile(path)
	v.SetConfigType("yaml")

	// 默认值
	v.SetDefault("web.addr", "0.0.0.0:7001")
	v.SetDefault("web.production", false)
	v.SetDefault("web.jwt_secret", "jetlinks-edge-default-secret-change-me")
	v.SetDefault("web.token_ttl", "24h")
	v.SetDefault("web.default_user", "admin")
	v.SetDefault("web.default_password", "admin123")
	v.SetDefault("web.static_dir", "")
	v.SetDefault("web.trusted_proxies", []string{})
	v.SetDefault("web.allowed_origins", []string{})
	v.SetDefault("web.metrics_mode", "open")
	v.SetDefault("web.audit_retention", "720h")
	v.SetDefault("web.audit_max_rows", 5000)
	v.SetDefault("web.tls_cert", "")
	v.SetDefault("web.tls_key", "")

	v.SetDefault("log.level", "info")
	v.SetDefault("log.output", "stdout")
	v.SetDefault("log.format", "console")
	v.SetDefault("log.max_size_mb", 50)
	v.SetDefault("log.max_backups", 5)
	v.SetDefault("log.max_age_days", 14)

	v.SetDefault("storage.driver", "sqlite")
	v.SetDefault("storage.dsn", "data/jetlinks-edge.db")
	v.SetDefault("storage.queue_dir", "data/queue")
	v.SetDefault("storage.max_queue_bytes", int64(64*1024*1024))
	v.SetDefault("storage.backup_interval", "0s")
	v.SetDefault("storage.backup_max_keep", 10)
	v.SetDefault("storage.encryption_key", "")

	v.SetDefault("collector.max_concurrency", 100)
	v.SetDefault("collector.read_timeout", "3s")
	v.SetDefault("collector.write_timeout", "3s")
	v.SetDefault("collector.reconnect_delay", "5s")
	v.SetDefault("collector.packet_trace_size", 200)
	v.SetDefault("collector.history_enabled", false)
	v.SetDefault("collector.history_interval", "60s")
	v.SetDefault("collector.history_retention", "168h")
	v.SetDefault("collector.alarm_retention", "720h")
	v.SetDefault("plugins.enabled", true)
	v.SetDefault("plugins.directory", "plugins")
	v.SetDefault("plugins.allow_upload", true)

	// 环境变量覆盖
	v.SetEnvPrefix("JETLINKS_EDGE")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	if err := v.ReadInConfig(); err != nil {
		// SetConfigFile 在文件不存在时返回 os.ErrNotExist (*fs.PathError)，这里兼容两类错误。
		var notFound viper.ConfigFileNotFoundError
		if !errors.Is(err, os.ErrNotExist) && !errors.As(err, &notFound) {
			return nil, fmt.Errorf("read config: %w", err)
		}
	}

	cfg := &Config{}
	if err := v.Unmarshal(cfg); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}

	// dsn 相对路径解析：相对可执行文件所在目录（而不是当前工作目录）。
	// 避免 `cd /tmp && ./bin/jetlinks-edge` 时 db 跑到 /tmp/data 下。
	if (cfg.Storage.Driver == "sqlite" || cfg.Storage.Driver == "") && !strings.HasPrefix(cfg.Storage.DSN, "/") && !strings.HasPrefix(cfg.Storage.DSN, ":memory:") && !strings.HasPrefix(cfg.Storage.DSN, "file:") {
		if exe, err := os.Executable(); err == nil {
			base := filepath.Dir(exe)
			cfg.Storage.DSN = filepath.Join(base, cfg.Storage.DSN)
			_ = os.MkdirAll(filepath.Dir(cfg.Storage.DSN), 0755)
		}
	}
	if cfg.Storage.QueueDir != "" && !filepath.IsAbs(cfg.Storage.QueueDir) {
		if exe, err := os.Executable(); err == nil {
			base := filepath.Dir(exe)
			cfg.Storage.QueueDir = filepath.Join(base, cfg.Storage.QueueDir)
		}
	}
	if cfg.Plugins.Directory != "" && !filepath.IsAbs(cfg.Plugins.Directory) {
		base, err := filepath.Abs(filepath.Dir(path))
		if err == nil {
			cfg.Plugins.Directory = filepath.Join(base, cfg.Plugins.Directory)
		}
	}
	if cfg.Web.TLSCert != "" && !filepath.IsAbs(cfg.Web.TLSCert) {
		if base, err := filepath.Abs(filepath.Dir(path)); err == nil {
			cfg.Web.TLSCert = filepath.Join(base, cfg.Web.TLSCert)
		}
	}
	if cfg.Web.TLSKey != "" && !filepath.IsAbs(cfg.Web.TLSKey) {
		if base, err := filepath.Abs(filepath.Dir(path)); err == nil {
			cfg.Web.TLSKey = filepath.Join(base, cfg.Web.TLSKey)
		}
	}

	return cfg, nil
}

func validMetricsMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "open", "localhost", "private", "auth":
		return true
	default:
		return false
	}
}

func validLogFormat(format string) bool {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "console", "json":
		return true
	default:
		return false
	}
}

// Validate 校验会影响运行稳定性和安全边界的基础配置。
func (c *Config) Validate() error {
	switch strings.ToLower(c.Storage.Driver) {
	case "", "sqlite", "postgres", "postgresql":
	default:
		return fmt.Errorf("storage.driver %q is unsupported (want sqlite or postgres)", c.Storage.Driver)
	}
	switch {
	case c.Web.Addr == "":
		return fmt.Errorf("web.addr is required")
	case (strings.TrimSpace(c.Web.TLSCert) != "") != (strings.TrimSpace(c.Web.TLSKey) != ""):
		return fmt.Errorf("web.tls_cert and web.tls_key must both be set")
	case c.Web.JWTSecret == "":
		return fmt.Errorf("web.jwt_secret is required")
	case c.Web.Production && c.Web.JWTSecret == "jetlinks-edge-default-secret-change-me":
		return fmt.Errorf("web.jwt_secret must be changed in production mode")
	case c.Web.Production && len(c.Web.JWTSecret) < 16:
		return fmt.Errorf("web.jwt_secret must be at least 16 characters in production mode")
	case c.Web.Production && c.Web.DefaultPassword == "admin123":
		return fmt.Errorf("web.default_password must be changed in production mode")
	case c.Web.TokenTTL <= 0:
		return fmt.Errorf("web.token_ttl must be greater than zero")
	case !validLogFormat(c.Log.Format):
		return fmt.Errorf("log.format %q is unsupported (want console or json)", c.Log.Format)
	case c.Log.MaxSizeMB < 0:
		return fmt.Errorf("log.max_size_mb must be non-negative")
	case c.Log.MaxBackups < 0:
		return fmt.Errorf("log.max_backups must be non-negative")
	case c.Log.MaxAgeDays < 0:
		return fmt.Errorf("log.max_age_days must be non-negative")
	case c.Storage.DSN == "":
		return fmt.Errorf("storage.dsn is required")
	case c.Storage.MaxQueueBytes < 0:
		return fmt.Errorf("storage.max_queue_bytes must be non-negative")
	case c.Storage.BackupInterval < 0:
		return fmt.Errorf("storage.backup_interval must be non-negative")
	case c.Storage.BackupMaxKeep < 0:
		return fmt.Errorf("storage.backup_max_keep must be non-negative")
	case strings.TrimSpace(c.Storage.EncryptionKey) != "" && len(c.Storage.EncryptionKey) < 16:
		return fmt.Errorf("storage.encryption_key must be at least 16 characters when set")
	case c.Collector.MaxConcurrency <= 0:
		return fmt.Errorf("collector.max_concurrency must be greater than zero")
	case c.Collector.ReadTimeout <= 0:
		return fmt.Errorf("collector.read_timeout must be greater than zero")
	case c.Collector.WriteTimeout <= 0:
		return fmt.Errorf("collector.write_timeout must be greater than zero")
	case c.Collector.ReconnectDelay <= 0:
		return fmt.Errorf("collector.reconnect_delay must be greater than zero")
	case c.Collector.PacketTraceSize < 0:
		return fmt.Errorf("collector.packet_trace_size must be non-negative")
	case c.Collector.AlarmRetention < 0:
		return fmt.Errorf("collector.alarm_retention must be non-negative")
	case c.Plugins.Enabled && c.Plugins.Directory == "":
		return fmt.Errorf("plugins.directory is required when plugins are enabled")
	case !validMetricsMode(c.Web.MetricsMode):
		return fmt.Errorf("web.metrics_mode %q is unsupported (want open, localhost, private, or auth)", c.Web.MetricsMode)
	case c.Web.AuditRetention < 0:
		return fmt.Errorf("web.audit_retention must be non-negative")
	case c.Web.AuditMaxRows < 0:
		return fmt.Errorf("web.audit_max_rows must be non-negative")
	case c.Collector.HistoryEnabled && c.Collector.HistoryInterval <= 0:
		return fmt.Errorf("collector.history_interval must be greater than zero when history is enabled")
	case c.Collector.HistoryEnabled && c.Collector.HistoryRetention <= 0:
		return fmt.Errorf("collector.history_retention must be greater than zero when history is enabled")
	default:
		for _, proxy := range c.Web.TrustedProxies {
			if net.ParseIP(proxy) != nil {
				continue
			}
			if _, _, err := net.ParseCIDR(proxy); err != nil {
				return fmt.Errorf("web.trusted_proxies contains invalid IP or CIDR %q", proxy)
			}
		}
		return nil
	}
}
