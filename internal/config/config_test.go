package config

import (
	"testing"
	"time"
)

func TestValidateRejectsInvalidCollectorConcurrency(t *testing.T) {
	cfg := &Config{
		Web:     WebConfig{Addr: ":7001", JWTSecret: "secret", TokenTTL: time.Hour},
		Storage: StorageConfig{DSN: "edge.db"},
		Collector: CollectorConfig{
			MaxConcurrency: 0,
			ReadTimeout:    time.Second,
			WriteTimeout:   time.Second,
			ReconnectDelay: time.Second,
		},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid max concurrency to be rejected")
	}
}

func TestValidateRejectsDefaultCredentialsInProduction(t *testing.T) {
	cfg := &Config{
		Web: WebConfig{
			Addr:            ":7001",
			Production:      true,
			JWTSecret:       "jetlinks-edge-default-secret-change-me",
			DefaultPassword: "admin123",
			TokenTTL:        time.Hour,
		},
		Storage: StorageConfig{DSN: "edge.db"},
		Collector: CollectorConfig{
			MaxConcurrency: 1,
			ReadTimeout:    time.Second,
			WriteTimeout:   time.Second,
			ReconnectDelay: time.Second,
		},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected production mode to reject default credentials")
	}
	cfg.Web.JWTSecret = "short"
	cfg.Web.DefaultPassword = "changed-password"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected production mode to reject short jwt secret")
	}
	cfg.Web.JWTSecret = "production-secret-at-least-16"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("unexpected production config error: %v", err)
	}
}

func TestValidateTrustedProxies(t *testing.T) {
	cfg := &Config{
		Web:       WebConfig{Addr: "0.0.0.0:7001", JWTSecret: "secret", DefaultPassword: "secret", TokenTTL: time.Hour, TrustedProxies: []string{"not-a-network"}},
		Storage:   StorageConfig{DSN: "edge.db"},
		Collector: CollectorConfig{MaxConcurrency: 1, ReadTimeout: time.Second, WriteTimeout: time.Second, ReconnectDelay: time.Second},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid trusted proxy to be rejected")
	}
	cfg.Web.TrustedProxies = []string{"127.0.0.1", "10.0.0.0/8"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid trusted proxies rejected: %v", err)
	}
}

func TestLoadUsesDefaultsWhenFileDoesNotExist(t *testing.T) {
	cfg, err := Load("/nonexistent/path/jetlinks-edge-does-not-exist.yaml")
	if err != nil {
		t.Fatalf("Load missing file failed: %v", err)
	}
	if cfg.Web.Addr != "0.0.0.0:7001" || cfg.Storage.Driver != "sqlite" || cfg.Collector.PacketTraceSize != 200 {
		t.Fatalf("unexpected default config: %+v", cfg)
	}
}

func TestValidateRejectsUnsupportedStorageDriver(t *testing.T) {
	cfg := &Config{
		Web:       WebConfig{Addr: ":7001", JWTSecret: "secret", TokenTTL: time.Hour},
		Storage:   StorageConfig{Driver: "mysql", DSN: "edge.db"},
		Collector: CollectorConfig{MaxConcurrency: 1, ReadTimeout: time.Second, WriteTimeout: time.Second, ReconnectDelay: time.Second},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected unsupported storage driver to be rejected")
	}
}

func TestValidateTLSLogAndAlarmOptions(t *testing.T) {
	base := func() *Config {
		return &Config{
			Web:       WebConfig{Addr: ":7001", JWTSecret: "secret", TokenTTL: time.Hour},
			Log:       LogConfig{Level: "info", Output: "stdout", Format: "console", MaxSizeMB: 50, MaxBackups: 5, MaxAgeDays: 14},
			Storage:   StorageConfig{DSN: "edge.db"},
			Collector: CollectorConfig{MaxConcurrency: 1, ReadTimeout: time.Second, WriteTimeout: time.Second, ReconnectDelay: time.Second, AlarmRetention: 720 * time.Hour},
		}
	}

	c := base()
	c.Web.TLSCert = "/etc/ssl/server.crt"
	if err := c.Validate(); err == nil {
		t.Fatal("expected tls_cert without tls_key to be rejected")
	}
	c.Web.TLSKey = "/etc/ssl/server.key"
	if err := c.Validate(); err != nil {
		t.Fatalf("expected paired TLS cert/key to pass, got %v", err)
	}

	c = base()
	c.Log.Format = "xml"
	if err := c.Validate(); err == nil {
		t.Fatal("expected unsupported log.format to be rejected")
	}
	c.Log.Format = "json"
	if err := c.Validate(); err != nil {
		t.Fatalf("expected json log.format to pass, got %v", err)
	}

	c = base()
	c.Log.MaxSizeMB = -1
	if err := c.Validate(); err == nil {
		t.Fatal("expected negative log.max_size_mb to be rejected")
	}

	c = base()
	c.Collector.AlarmRetention = -time.Second
	if err := c.Validate(); err == nil {
		t.Fatal("expected negative collector.alarm_retention to be rejected")
	}

	c = base()
	c.Storage.EncryptionKey = "too-short"
	if err := c.Validate(); err == nil {
		t.Fatal("expected short storage.encryption_key to be rejected")
	}
	c.Storage.EncryptionKey = "valid-encryption-key-16"
	if err := c.Validate(); err != nil {
		t.Fatalf("expected valid storage.encryption_key to pass, got %v", err)
	}
}
