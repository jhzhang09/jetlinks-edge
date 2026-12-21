// Command north-webhook is a jetlinks-edge-plugin/v2 northbound plugin that
// delivers telemetry messages to HTTP/HTTPS webhooks with optional HMAC-SHA256
// signatures, custom headers, and retries.
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhzhang09/jetlinks-edge/pkg/pluginsdk"
)

func buildManifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion: pluginsdk.ProtocolVersionV2,
		Kind:       pluginsdk.KindNorth,
		Command:    "./north-webhook",
		Descriptor: pluginsdk.ExtensionDescriptor{
			Type:         "http-webhook",
			Name:         "HTTP Webhook",
			Description:  "Push telemetry payloads to HTTP/HTTPS webhook endpoints with optional HMAC-SHA256 signing and retries.",
			Version:      "1.0.0",
			Capabilities: []string{"report", "shared-connection"},
			ConfigSchema: []pluginsdk.ConfigField{
				{Key: "url", Label: "Webhook URL", Type: pluginsdk.ConfigFieldText, Required: true, Placeholder: "https://example.com/hook"},
				{
					Key:          "method",
					Label:        "HTTP Method",
					Type:         pluginsdk.ConfigFieldSelect,
					DefaultValue: "POST",
					Options: []pluginsdk.ConfigOption{
						{Label: "POST", Value: "POST"},
						{Label: "PUT", Value: "PUT"},
					},
				},
				{Key: "timeoutSec", Label: "Timeout (s)", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 5, Min: pluginsdk.Float64Ptr(1), Max: pluginsdk.Float64Ptr(60)},
				{Key: "retryCount", Label: "Retry Count", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 2, Min: pluginsdk.Float64Ptr(0), Max: pluginsdk.Float64Ptr(5)},
				{Key: "secret", Label: "HMAC Secret", Type: pluginsdk.ConfigFieldPassword, Description: "Optional key for X-JetLinks-Signature (HMAC-SHA256)."},
				{Key: "headersJson", Label: "Custom Headers (JSON)", Type: pluginsdk.ConfigFieldTextarea, Placeholder: `{"Authorization":"Bearer xxx"}`},
			},
			BindingSchema: []pluginsdk.ConfigField{
				{Key: "urlOverride", Label: "URL Override", Type: pluginsdk.ConfigFieldText, Placeholder: "Optional per-group webhook URL"},
				{Key: "eventName", Label: "Event Name", Type: pluginsdk.ConfigFieldText, DefaultValue: "property-report"},
			},
		},
	}
}

type webhookInstance struct {
	url        string
	method     string
	retryCount int
	secret     string
	headers    map[string]string
	client     *http.Client

	mu            sync.RWMutex
	connected     bool
	lastError     string
	published     int64
	publishFailed int64
}

func newWebhookInstance(cfg map[string]interface{}) (*webhookInstance, error) {
	rawURL, _ := cfg["url"].(string)
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errors.New("config.url is required")
	}
	method, _ := cfg["method"].(string)
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = http.MethodPost
	}
	if method != http.MethodPost && method != http.MethodPut {
		return nil, fmt.Errorf("unsupported HTTP method %q", method)
	}
	timeoutSec := intFromConfig(cfg, "timeoutSec", 5)
	if timeoutSec <= 0 {
		timeoutSec = 5
	}
	retryCount := intFromConfig(cfg, "retryCount", 2)
	if retryCount < 0 {
		retryCount = 0
	}
	secret, _ := cfg["secret"].(string)

	headers := map[string]string{}
	if rawHeaders, ok := cfg["headersJson"].(string); ok && strings.TrimSpace(rawHeaders) != "" {
		if err := json.Unmarshal([]byte(rawHeaders), &headers); err != nil {
			return nil, fmt.Errorf("invalid config.headersJson: %w", err)
		}
	}

	return &webhookInstance{
		url:        rawURL,
		method:     method,
		retryCount: retryCount,
		secret:     secret,
		headers:    headers,
		client:     &http.Client{Timeout: time.Duration(timeoutSec) * time.Second},
		connected:  true,
	}, nil
}

func (w *webhookInstance) Send(ctx context.Context, msg pluginsdk.NorthMessage) error {
	targetURL := w.url
	eventName := msg.Type
	if eventName == "" {
		eventName = "property-report"
	}
	if msg.BindingConfig != nil {
		if override, _ := msg.BindingConfig["urlOverride"].(string); strings.TrimSpace(override) != "" {
			targetURL = strings.TrimSpace(override)
		}
		if ev, _ := msg.BindingConfig["eventName"].(string); strings.TrimSpace(ev) != "" {
			eventName = strings.TrimSpace(ev)
		}
	}

	ts := msg.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	bodyMap := map[string]interface{}{
		"event":     eventName,
		"groupId":   msg.GroupID,
		"productId": msg.ProductID,
		"deviceId":  msg.DeviceID,
		"timestamp": ts.Format(time.RFC3339Nano),
	}
	if msg.Payload != nil {
		if props, ok := msg.Payload["properties"]; ok {
			bodyMap["properties"] = props
		} else {
			bodyMap["properties"] = msg.Payload
		}
		if changes, ok := msg.Payload["changes"]; ok {
			bodyMap["changes"] = changes
		}
	}

	body, err := json.Marshal(bodyMap)
	if err != nil {
		w.recordFailure(err)
		return err
	}

	var lastErr error
	attempts := w.retryCount + 1
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(100*(1<<uint(attempt-1))) * time.Millisecond
			if backoff > 2*time.Second {
				backoff = 2 * time.Second
			}
			select {
			case <-ctx.Done():
				w.recordFailure(ctx.Err())
				return ctx.Err()
			case <-time.After(backoff):
			}
		}

		statusCode, reqErr := w.postOnce(ctx, targetURL, body, ts)
		if reqErr == nil {
			w.mu.Lock()
			w.connected = true
			w.lastError = ""
			w.published++
			w.mu.Unlock()
			return nil
		}
		lastErr = reqErr
		if statusCode >= 400 && statusCode < 500 && statusCode != http.StatusTooManyRequests {
			break
		}
	}

	w.recordFailure(lastErr)
	return lastErr
}

func (w *webhookInstance) postOnce(ctx context.Context, targetURL string, body []byte, ts time.Time) (int, error) {
	req, err := http.NewRequestWithContext(ctx, w.method, targetURL, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range w.headers {
		req.Header.Set(k, v)
	}
	if w.secret != "" {
		tsStr := strconv.FormatInt(ts.UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(w.secret))
		_, _ = mac.Write([]byte(tsStr))
		_, _ = mac.Write([]byte("."))
		_, _ = mac.Write(body)
		req.Header.Set("X-JetLinks-Timestamp", tsStr)
		req.Header.Set("X-JetLinks-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}

	resp, err := w.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("webhook HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

func (w *webhookInstance) recordFailure(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.connected = false
	w.publishFailed++
	if err != nil {
		w.lastError = err.Error()
	}
}

func (w *webhookInstance) State() pluginsdk.NorthState {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return pluginsdk.NorthState{
		Connected: w.connected,
		LastError: w.lastError,
		Stats: map[string]int64{
			"published":     w.published,
			"publishFailed": w.publishFailed,
		},
	}
}

func (w *webhookInstance) Close() error {
	w.client.CloseIdleConnections()
	w.mu.Lock()
	w.connected = false
	w.mu.Unlock()
	return nil
}

func intFromConfig(cfg map[string]interface{}, key string, fallback int) int {
	switch v := cfg[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return fallback
	}
}

func main() {
	printManifest := flag.Bool("print-manifest", false, "Print plugin manifest JSON and exit")
	flag.Parse()

	if *printManifest {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(buildManifest()); err != nil {
			pluginsdk.Logf("encode manifest failed: %v", err)
			os.Exit(1)
		}
		return
	}

	err := pluginsdk.ServeNorth(context.Background(), func(_ context.Context, init pluginsdk.InstanceInit, _ pluginsdk.NorthHost) (pluginsdk.NorthInstance, error) {
		return newWebhookInstance(init.Config)
	})
	if err != nil {
		pluginsdk.Logf("north-webhook exited: %v", err)
		os.Exit(1)
	}
}
