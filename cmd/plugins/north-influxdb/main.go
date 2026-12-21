// Command north-influxdb is a jetlinks-edge-plugin/v2 northbound plugin that
// encodes telemetry and event messages as InfluxDB Line Protocol and pushes
// them to InfluxDB v2 / compatible HTTP write endpoints.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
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
		Command:    "./north-influxdb",
		Descriptor: pluginsdk.ExtensionDescriptor{
			Type:         "influxdb-line",
			Name:         "InfluxDB / Line Protocol",
			Description:  "Push telemetry and rule events to InfluxDB v2 or VictoriaMetrics using InfluxDB Line Protocol.",
			Version:      "1.0.0",
			Capabilities: []string{"report", "shared-connection"},
			ConfigSchema: []pluginsdk.ConfigField{
				{Key: "writeUrl", Label: "Write URL", Type: pluginsdk.ConfigFieldText, Required: true, Placeholder: "http://127.0.0.1:8086/api/v2/write"},
				{Key: "org", Label: "Organization", Type: pluginsdk.ConfigFieldText, Placeholder: "edge-org"},
				{Key: "bucket", Label: "Bucket", Type: pluginsdk.ConfigFieldText, Placeholder: "telemetry"},
				{Key: "token", Label: "API Token", Type: pluginsdk.ConfigFieldPassword},
				{
					Key:          "precision",
					Label:        "Precision",
					Type:         pluginsdk.ConfigFieldSelect,
					DefaultValue: "ms",
					Options: []pluginsdk.ConfigOption{
						{Label: "Nanoseconds (ns)", Value: "ns"},
						{Label: "Microseconds (us)", Value: "us"},
						{Label: "Milliseconds (ms)", Value: "ms"},
						{Label: "Seconds (s)", Value: "s"},
					},
				},
				{Key: "measurement", Label: "Default Measurement", Type: pluginsdk.ConfigFieldText, DefaultValue: "edge_telemetry"},
				{Key: "timeoutSec", Label: "Timeout (s)", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 5, Min: pluginsdk.Float64Ptr(1), Max: pluginsdk.Float64Ptr(60)},
				{Key: "retryCount", Label: "Retry Count", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 2, Min: pluginsdk.Float64Ptr(0), Max: pluginsdk.Float64Ptr(5)},
				{Key: "extraTagsJson", Label: "Extra Tags (JSON)", Type: pluginsdk.ConfigFieldTextarea, Placeholder: `{"site":"plant-a"}`},
			},
			BindingSchema: []pluginsdk.ConfigField{
				{Key: "measurementOverride", Label: "Measurement Override", Type: pluginsdk.ConfigFieldText},
				{Key: "extraTagsJson", Label: "Extra Tags (JSON)", Type: pluginsdk.ConfigFieldTextarea, Placeholder: `{"line":"line-1"}`},
			},
		},
	}
}

type influxInstance struct {
	writeURL    string
	token       string
	precision   string
	measurement string
	retryCount  int
	extraTags   map[string]string
	client      *http.Client

	mu            sync.RWMutex
	connected     bool
	lastError     string
	published     int64
	publishFailed int64
}

func newInfluxInstance(cfg map[string]interface{}) (*influxInstance, error) {
	rawURL := strings.TrimSpace(strFromConfig(cfg, "writeUrl"))
	if rawURL == "" {
		return nil, errors.New("config.writeUrl is required")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("invalid writeUrl %q", rawURL)
	}
	precision := strings.ToLower(strings.TrimSpace(strFromConfig(cfg, "precision")))
	if precision == "" {
		precision = "ms"
	}
	switch precision {
	case "ns", "us", "ms", "s":
	default:
		return nil, fmt.Errorf("unsupported precision %q", precision)
	}
	measurement := strings.TrimSpace(strFromConfig(cfg, "measurement"))
	if measurement == "" {
		measurement = "edge_telemetry"
	}
	timeoutSec := intFromConfig(cfg, "timeoutSec", 5)
	if timeoutSec <= 0 {
		timeoutSec = 5
	}
	retryCount := intFromConfig(cfg, "retryCount", 2)
	if retryCount < 0 {
		retryCount = 0
	}
	extraTags, err := parseStringMapJSON(strFromConfig(cfg, "extraTagsJson"))
	if err != nil {
		return nil, fmt.Errorf("invalid extraTagsJson: %w", err)
	}

	q := parsed.Query()
	org := strings.TrimSpace(strFromConfig(cfg, "org"))
	bucket := strings.TrimSpace(strFromConfig(cfg, "bucket"))
	if org != "" {
		q.Set("org", org)
	}
	if bucket != "" {
		q.Set("bucket", bucket)
	}
	q.Set("precision", precision)
	parsed.RawQuery = q.Encode()

	return &influxInstance{
		writeURL:    parsed.String(),
		token:       strFromConfig(cfg, "token"),
		precision:   precision,
		measurement: measurement,
		retryCount:  retryCount,
		extraTags:   extraTags,
		client:      &http.Client{Timeout: time.Duration(timeoutSec) * time.Second},
	}, nil
}

func parseStringMapJSON(raw string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if strings.TrimSpace(k) != "" && v != nil {
			out[strings.TrimSpace(k)] = fmt.Sprint(v)
		}
	}
	return out, nil
}

func escapeMeasurement(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `,`, `\,`, ` `, `\ `)
	return r.Replace(s)
}

func escapeTagOrFieldKey(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `,`, `\,`, `=`, `\=`, ` `, `\ `)
	return r.Replace(s)
}

func formatFieldValue(v interface{}) (string, bool) {
	if v == nil {
		return "", false
	}
	switch val := v.(type) {
	case bool:
		return strconv.FormatBool(val), true
	case int:
		return strconv.Itoa(val) + "i", true
	case int8:
		return strconv.FormatInt(int64(val), 10) + "i", true
	case int16:
		return strconv.FormatInt(int64(val), 10) + "i", true
	case int32:
		return strconv.FormatInt(int64(val), 10) + "i", true
	case int64:
		return strconv.FormatInt(val, 10) + "i", true
	case uint:
		return strconv.FormatUint(uint64(val), 10) + "u", true
	case uint8:
		return strconv.FormatUint(uint64(val), 10) + "u", true
	case uint16:
		return strconv.FormatUint(uint64(val), 10) + "u", true
	case uint32:
		return strconv.FormatUint(uint64(val), 10) + "u", true
	case uint64:
		return strconv.FormatUint(val, 10) + "u", true
	case float32:
		return strconv.FormatFloat(float64(val), 'g', -1, 32), true
	case float64:
		return strconv.FormatFloat(val, 'g', -1, 64), true
	case json.Number:
		return val.String(), true
	case string:
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(val)
		return `"` + escaped + `"`, true
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return "", false
		}
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(string(b))
		return `"` + escaped + `"`, true
	}
}

func formatTimestamp(ts time.Time, precision string) string {
	if ts.IsZero() {
		ts = time.Now()
	}
	switch precision {
	case "ns":
		return strconv.FormatInt(ts.UnixNano(), 10)
	case "us":
		return strconv.FormatInt(ts.UnixMicro(), 10)
	case "s":
		return strconv.FormatInt(ts.Unix(), 10)
	default:
		return strconv.FormatInt(ts.UnixMilli(), 10)
	}
}

func (in *influxInstance) formatLine(msg pluginsdk.NorthMessage) (string, error) {
	measurement := in.measurement
	tags := map[string]string{}
	for k, v := range in.extraTags {
		tags[k] = v
	}
	if msg.GroupID != "" {
		tags["group_id"] = msg.GroupID
	}
	if msg.ProductID != "" {
		tags["product_id"] = msg.ProductID
	}
	if msg.DeviceID != "" {
		tags["device_id"] = msg.DeviceID
	}
	if msg.BindingConfig != nil {
		if m, ok := msg.BindingConfig["measurementOverride"].(string); ok && strings.TrimSpace(m) != "" {
			measurement = strings.TrimSpace(m)
		}
		if rawExtra, ok := msg.BindingConfig["extraTagsJson"].(string); ok && strings.TrimSpace(rawExtra) != "" {
			if bm, err := parseStringMapJSON(rawExtra); err == nil {
				for k, v := range bm {
					tags[k] = v
				}
			}
		}
	}

	var rawFields map[string]interface{}
	if strings.EqualFold(msg.Type, "event") {
		eventName := "event"
		if msg.Payload != nil {
			if ev, ok := msg.Payload["event"].(string); ok && strings.TrimSpace(ev) != "" {
				eventName = strings.TrimSpace(ev)
			}
			if data, ok := msg.Payload["data"].(map[string]interface{}); ok {
				rawFields = data
			} else {
				rawFields = msg.Payload
			}
		}
		tags["event"] = eventName
	} else {
		if msg.Payload != nil {
			if props, ok := msg.Payload["properties"].(map[string]interface{}); ok {
				rawFields = props
			} else {
				rawFields = msg.Payload
			}
		}
	}

	fieldKeys := make([]string, 0, len(rawFields))
	for k := range rawFields {
		if strings.TrimSpace(k) != "" {
			fieldKeys = append(fieldKeys, k)
		}
	}
	sort.Strings(fieldKeys)

	fields := make([]string, 0, len(fieldKeys))
	for _, k := range fieldKeys {
		encoded, ok := formatFieldValue(rawFields[k])
		if !ok {
			continue
		}
		fields = append(fields, escapeTagOrFieldKey(k)+"="+encoded)
	}
	if len(fields) == 0 {
		return "", nil
	}

	tagKeys := make([]string, 0, len(tags))
	for k, v := range tags {
		if strings.TrimSpace(k) != "" && v != "" {
			tagKeys = append(tagKeys, k)
		}
	}
	sort.Strings(tagKeys)

	var line strings.Builder
	line.WriteString(escapeMeasurement(measurement))
	for _, k := range tagKeys {
		line.WriteByte(',')
		line.WriteString(escapeTagOrFieldKey(k))
		line.WriteByte('=')
		line.WriteString(escapeTagOrFieldKey(tags[k]))
	}
	line.WriteByte(' ')
	line.WriteString(strings.Join(fields, ","))
	line.WriteByte(' ')
	line.WriteString(formatTimestamp(msg.Timestamp, in.precision))
	return line.String(), nil
}

func (in *influxInstance) Send(ctx context.Context, msg pluginsdk.NorthMessage) error {
	line, err := in.formatLine(msg)
	if err != nil {
		return err
	}
	if line == "" {
		return nil
	}
	payload := []byte(line)
	var lastErr error
	attempts := in.retryCount + 1
retryLoop:
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			delay := time.Duration(attempt*150) * time.Millisecond
			select {
			case <-ctx.Done():
				lastErr = ctx.Err()
				break retryLoop
			case <-time.After(delay):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, in.writeURL, bytes.NewReader(payload))
		if err != nil {
			lastErr = err
			break
		}
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		if in.token != "" {
			req.Header.Set("Authorization", "Token "+in.token)
		}
		resp, err := in.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			in.mu.Lock()
			in.connected = true
			in.lastError = ""
			in.published++
			in.mu.Unlock()
			return nil
		}
		lastErr = fmt.Errorf("influxdb HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
		// Do not retry client errors except 429 Too Many Requests.
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			break
		}
	}

	in.mu.Lock()
	in.connected = false
	in.lastError = lastErr.Error()
	in.publishFailed++
	in.mu.Unlock()
	return lastErr
}

func (in *influxInstance) State() pluginsdk.NorthState {
	in.mu.RLock()
	defer in.mu.RUnlock()
	return pluginsdk.NorthState{
		Connected: in.connected,
		LastError: in.lastError,
		Stats: map[string]int64{
			"published":     in.published,
			"publishFailed": in.publishFailed,
		},
	}
}

func (in *influxInstance) Close() error {
	in.client.CloseIdleConnections()
	return nil
}

func strFromConfig(cfg map[string]interface{}, key string) string {
	if cfg == nil {
		return ""
	}
	if s, ok := cfg[key].(string); ok {
		return s
	}
	return ""
}

func intFromConfig(cfg map[string]interface{}, key string, def int) int {
	if cfg == nil {
		return def
	}
	switch v := cfg[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	}
	return def
}

func main() {
	printManifest := flag.Bool("print-manifest", false, "Print plugin manifest JSON and exit")
	flag.Parse()

	if *printManifest {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(buildManifest()); err != nil {
			fmt.Fprintf(os.Stderr, "encode manifest: %v\n", err)
			os.Exit(1)
		}
		return
	}

	err := pluginsdk.ServeNorth(context.Background(), func(_ context.Context, init pluginsdk.InstanceInit, _ pluginsdk.NorthHost) (pluginsdk.NorthInstance, error) {
		return newInfluxInstance(init.Config)
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "north-influxdb exited: %v\n", err)
		os.Exit(1)
	}
}
