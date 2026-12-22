// Package mqtttls provides optional, backward-compatible TLS/mTLS configuration
// helpers shared by the built-in MQTT northbound apps.
//
// Non-TLS schemes (e.g., tcp://, ws://) always return (nil, nil) so existing
// plaintext broker configurations continue working unchanged.
package mqtttls

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

// Config holds optional TLS/mTLS settings for MQTT northbound connections.
type Config struct {
	CACert             string `json:"caCert,omitempty"`
	ClientCert         string `json:"clientCert,omitempty"`
	ClientKey          string `json:"clientKey,omitempty"`
	InsecureSkipVerify bool   `json:"insecureSkipVerify,omitempty"`
}

// IsTLSScheme reports whether broker uses a TLS-enabled URL scheme.
func IsTLSScheme(broker string) bool {
	lower := strings.ToLower(strings.TrimSpace(broker))
	return strings.HasPrefix(lower, "tls://") ||
		strings.HasPrefix(lower, "ssl://") ||
		strings.HasPrefix(lower, "tcps://") ||
		strings.HasPrefix(lower, "wss://")
}

// Validate checks certificate pairing and eagerly parses TLS material when a
// TLS broker scheme is selected.
func Validate(broker string, cfg Config) error {
	hasCert := strings.TrimSpace(cfg.ClientCert) != ""
	hasKey := strings.TrimSpace(cfg.ClientKey) != ""
	if hasCert != hasKey {
		return errors.New("clientCert and clientKey must both be provided")
	}
	if !IsTLSScheme(broker) {
		return nil
	}
	_, err := BuildTLSConfig(broker, cfg)
	return err
}

// BuildTLSConfig builds a *tls.Config for TLS-enabled broker schemes.
// For non-TLS schemes it returns (nil, nil).
func BuildTLSConfig(broker string, cfg Config) (*tls.Config, error) {
	if !IsTLSScheme(broker) {
		return nil, nil
	}
	hasCert := strings.TrimSpace(cfg.ClientCert) != ""
	hasKey := strings.TrimSpace(cfg.ClientKey) != ""
	if hasCert != hasKey {
		return nil, errors.New("clientCert and clientKey must both be provided")
	}

	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: cfg.InsecureSkipVerify, // #nosec G402 -- explicit opt-in via northbound TLS config
	}

	if strings.TrimSpace(cfg.CACert) != "" {
		pemBytes, err := loadPEM(cfg.CACert)
		if err != nil {
			return nil, fmt.Errorf("load caCert: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, errors.New("load caCert: failed to parse PEM certificate")
		}
		tlsCfg.RootCAs = pool
	}

	if hasCert {
		certPEM, err := loadPEM(cfg.ClientCert)
		if err != nil {
			return nil, fmt.Errorf("load clientCert: %w", err)
		}
		keyPEM, err := loadPEM(cfg.ClientKey)
		if err != nil {
			return nil, fmt.Errorf("load clientKey: %w", err)
		}
		cert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, fmt.Errorf("load client key pair: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}

	return tlsCfg, nil
}

// ConfigFields returns the optional schema fields shared by MQTT northbound apps.
func ConfigFields() []core.ConfigField {
	return []core.ConfigField{
		{
			Key:         "caCert",
			Label:       "CA 证书（TLS）",
			Type:        core.ConfigFieldTextarea,
			Required:    false,
			Placeholder: "文件路径（如 /etc/ssl/ca.crt）或 PEM 内容；仅 tls:///ssl:///wss:// 生效",
		},
		{
			Key:         "clientCert",
			Label:       "客户端证书（mTLS）",
			Type:        core.ConfigFieldTextarea,
			Required:    false,
			Placeholder: "可选，客户端证书文件路径或 PEM 内容",
		},
		{
			Key:         "clientKey",
			Label:       "客户端私钥（mTLS）",
			Type:        core.ConfigFieldPassword,
			Required:    false,
			Placeholder: "可选，客户端私钥文件路径或 PEM 内容",
		},
		{
			Key:          "insecureSkipVerify",
			Label:        "跳过服务端证书校验（TLS）",
			Type:         core.ConfigFieldBoolean,
			DefaultValue: false,
			Description:  "仅用于自签名证书测试，生产环境建议配置 CA 证书",
		},
	}
}

func loadPEM(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.Contains(trimmed, "-----BEGIN ") {
		if !strings.Contains(trimmed, "\n") {
			trimmed = strings.ReplaceAll(trimmed, `\n`, "\n")
		}
		return []byte(trimmed), nil
	}
	return os.ReadFile(trimmed) // #nosec G304 -- user-configured certificate path
}
