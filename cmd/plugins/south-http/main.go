// Command south-http is a jetlinks-edge-plugin/v2 southbound plugin that polls
// HTTP/REST JSON endpoints, coalesces requests per endpoint, extracts values
// via JSON path expressions, and optionally writes values back via HTTP.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
		Kind:       pluginsdk.KindDriver,
		Command:    "./south-http",
		Descriptor: pluginsdk.ExtensionDescriptor{
			Type:         "http-poller",
			Name:         "HTTP/REST Poller",
			Description:  "Poll HTTP/REST JSON endpoints with request coalescing, JSONPath extraction, Bearer/Basic/Header auth, and HTTP write-back.",
			Version:      "1.0.0",
			Capabilities: []string{"polling", "read", "write", "validate-tag"},
			ConnectionSchema: []pluginsdk.ConfigField{
				{Key: "baseUrl", Label: "Base URL", Type: pluginsdk.ConfigFieldText, Required: true, Placeholder: "http://127.0.0.1:8080"},
				{Key: "defaultPath", Label: "Default Path", Type: pluginsdk.ConfigFieldText, Placeholder: "/api/telemetry"},
				{
					Key:          "method",
					Label:        "HTTP Method",
					Type:         pluginsdk.ConfigFieldSelect,
					DefaultValue: "GET",
					Options: []pluginsdk.ConfigOption{
						{Label: "GET", Value: "GET"},
						{Label: "POST", Value: "POST"},
					},
				},
				{Key: "requestBody", Label: "Request Body (POST)", Type: pluginsdk.ConfigFieldTextarea, Placeholder: `{"query":"all"}`},
				{Key: "timeoutSec", Label: "Timeout (s)", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 5, Min: pluginsdk.Float64Ptr(1), Max: pluginsdk.Float64Ptr(60)},
				{
					Key:          "authType",
					Label:        "Auth Type",
					Type:         pluginsdk.ConfigFieldSelect,
					DefaultValue: "none",
					Options: []pluginsdk.ConfigOption{
						{Label: "None", Value: "none"},
						{Label: "Bearer Token", Value: "bearer"},
						{Label: "Basic Auth", Value: "basic"},
						{Label: "Custom Header", Value: "header"},
					},
				},
				{Key: "authToken", Label: "Token / Header Value", Type: pluginsdk.ConfigFieldPassword},
				{Key: "username", Label: "Basic Username", Type: pluginsdk.ConfigFieldText},
				{Key: "password", Label: "Basic Password", Type: pluginsdk.ConfigFieldPassword},
				{Key: "headerName", Label: "Auth Header Name", Type: pluginsdk.ConfigFieldText, Placeholder: "X-API-Key"},
				{Key: "headersJson", Label: "Custom Headers (JSON)", Type: pluginsdk.ConfigFieldTextarea, Placeholder: `{"Accept":"application/json"}`},
				{Key: "insecureSkipVerify", Label: "Skip TLS Verify", Type: pluginsdk.ConfigFieldBoolean, DefaultValue: false},
			},
			TagSchema: []pluginsdk.ConfigField{
				{Key: "jsonPath", Label: "JSON Path", Type: pluginsdk.ConfigFieldText, Placeholder: "data.sensors[0].temp"},
				{Key: "endpoint", Label: "Endpoint Override", Type: pluginsdk.ConfigFieldText, Placeholder: "/api/sensors/1"},
				{Key: "writeEndpoint", Label: "Write Endpoint", Type: pluginsdk.ConfigFieldText, Placeholder: "/api/control"},
				{
					Key:          "writeMethod",
					Label:        "Write Method",
					Type:         pluginsdk.ConfigFieldSelect,
					DefaultValue: "POST",
					Options: []pluginsdk.ConfigOption{
						{Label: "POST", Value: "POST"},
						{Label: "PUT", Value: "PUT"},
						{Label: "PATCH", Value: "PATCH"},
					},
				},
				{Key: "writeTemplate", Label: "Write Body Template", Type: pluginsdk.ConfigFieldTextarea, DefaultValue: `{"name":"{{name}}","value":{{value}}}`},
			},
		},
	}
}

type pathSegment struct {
	key      string
	index    int
	hasIndex bool
}

func parseJSONPath(raw string) ([]pathSegment, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("json path is empty")
	}
	if strings.HasPrefix(s, "$.") {
		s = s[2:]
	} else if s == "$" {
		return nil, errors.New("json path cannot be root '$' alone")
	} else if strings.HasPrefix(s, "$[") {
		s = s[1:]
	}

	var segs []pathSegment
	i := 0
	n := len(s)
	for i < n {
		if s[i] == '.' {
			i++
			if i >= n {
				return nil, fmt.Errorf("invalid json path %q: trailing dot", raw)
			}
		}
		if s[i] == '[' {
			closeIdx := strings.IndexByte(s[i:], ']')
			if closeIdx < 0 {
				return nil, fmt.Errorf("invalid json path %q: unclosed '['", raw)
			}
			idxStr := strings.TrimSpace(s[i+1 : i+closeIdx])
			idx, err := strconv.Atoi(idxStr)
			if err != nil || idx < 0 {
				return nil, fmt.Errorf("invalid array index %q in json path %q", idxStr, raw)
			}
			segs = append(segs, pathSegment{index: idx, hasIndex: true})
			i += closeIdx + 1
			continue
		}
		start := i
		for i < n && s[i] != '.' && s[i] != '[' {
			if s[i] == ']' {
				return nil, fmt.Errorf("invalid json path %q: unexpected ']'", raw)
			}
			i++
		}
		key := strings.TrimSpace(s[start:i])
		if key == "" {
			return nil, fmt.Errorf("invalid json path %q: empty segment", raw)
		}
		segs = append(segs, pathSegment{key: key})
	}
	if len(segs) == 0 {
		return nil, fmt.Errorf("invalid json path %q", raw)
	}
	return segs, nil
}

func evalJSONPath(root interface{}, segs []pathSegment) (interface{}, error) {
	cur := root
	for _, seg := range segs {
		if seg.hasIndex {
			arr, ok := cur.([]interface{})
			if !ok {
				return nil, fmt.Errorf("expected array for index [%d], got %T", seg.index, cur)
			}
			if seg.index < 0 || seg.index >= len(arr) {
				return nil, fmt.Errorf("array index [%d] out of range (len=%d)", seg.index, len(arr))
			}
			cur = arr[seg.index]
			continue
		}
		obj, ok := cur.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("expected object for key %q, got %T", seg.key, cur)
		}
		next, exists := obj[seg.key]
		if !exists {
			return nil, fmt.Errorf("key %q not found", seg.key)
		}
		cur = next
	}
	return cur, nil
}

func coerceValue(val interface{}, dataType string) interface{} {
	if val == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(dataType)) {
	case "string":
		return fmt.Sprint(val)
	case "bool":
		switch v := val.(type) {
		case bool:
			return v
		case float64:
			return v != 0
		case string:
			if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
				return b
			}
		}
	case "int16", "uint16", "int32", "uint32", "int64", "uint64":
		switch v := val.(type) {
		case float64:
			return int64(v)
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return n
			}
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				return int64(f)
			}
		}
	case "float32", "float64":
		switch v := val.(type) {
		case float64:
			return v
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				return f
			}
		}
	}
	return val
}

type httpPollerInstance struct {
	baseURL     string
	defaultPath string
	method      string
	requestBody string
	authType    string
	authToken   string
	username    string
	password    string
	headerName  string
	headers     map[string]string
	client      *http.Client

	mu        sync.RWMutex
	connected bool
	lastError string
	lastTime  time.Time
	okReads   int64
	errReads  int64
	writes    int64
}

func newHTTPPollerInstance(cfg map[string]interface{}) (*httpPollerInstance, error) {
	baseURL := strings.TrimSpace(strFromConfig(cfg, "baseUrl"))
	if baseURL == "" {
		return nil, errors.New("config.baseUrl is required")
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("invalid baseUrl %q", baseURL)
	}
	method := strings.ToUpper(strings.TrimSpace(strFromConfig(cfg, "method")))
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPost {
		return nil, fmt.Errorf("unsupported method %q", method)
	}
	timeoutSec := intFromConfig(cfg, "timeoutSec", 5)
	if timeoutSec <= 0 {
		timeoutSec = 5
	}
	authType := strings.ToLower(strings.TrimSpace(strFromConfig(cfg, "authType")))
	if authType == "" {
		authType = "none"
	}
	switch authType {
	case "none", "bearer", "basic", "header":
	default:
		return nil, fmt.Errorf("unsupported authType %q", authType)
	}
	headers := map[string]string{}
	if rawHeaders := strings.TrimSpace(strFromConfig(cfg, "headersJson")); rawHeaders != "" {
		if err := json.Unmarshal([]byte(rawHeaders), &headers); err != nil {
			return nil, fmt.Errorf("invalid headersJson: %w", err)
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if skip, ok := cfg["insecureSkipVerify"].(bool); ok && skip {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // #nosec G402 -- explicit opt-in via plugin config
	}
	return &httpPollerInstance{
		baseURL:     strings.TrimRight(baseURL, "/"),
		defaultPath: strings.TrimSpace(strFromConfig(cfg, "defaultPath")),
		method:      method,
		requestBody: strFromConfig(cfg, "requestBody"),
		authType:    authType,
		authToken:   strFromConfig(cfg, "authToken"),
		username:    strFromConfig(cfg, "username"),
		password:    strFromConfig(cfg, "password"),
		headerName:  strings.TrimSpace(strFromConfig(cfg, "headerName")),
		headers:     headers,
		client: &http.Client{
			Timeout:   time.Duration(timeoutSec) * time.Second,
			Transport: transport,
		},
	}, nil
}

func (h *httpPollerInstance) resolveURL(endpoint string) (string, error) {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		ep = h.defaultPath
	}
	if strings.HasPrefix(ep, "http://") || strings.HasPrefix(ep, "https://") {
		return ep, nil
	}
	if ep == "" {
		return h.baseURL, nil
	}
	if !strings.HasPrefix(ep, "/") {
		ep = "/" + ep
	}
	return h.baseURL + ep, nil
}

func (h *httpPollerInstance) applyHeaders(req *http.Request, hasBody bool) {
	for k, v := range h.headers {
		req.Header.Set(k, v)
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if hasBody && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	switch h.authType {
	case "bearer":
		if h.authToken != "" {
			req.Header.Set("Authorization", "Bearer "+h.authToken)
		}
	case "basic":
		req.SetBasicAuth(h.username, h.password)
	case "header":
		if h.headerName != "" && h.authToken != "" {
			req.Header.Set(h.headerName, h.authToken)
		}
	}
}

func (h *httpPollerInstance) fetchJSON(ctx context.Context, method, targetURL, body string) (interface{}, error) {
	var bodyReader io.Reader
	hasBody := body != "" && method != http.MethodGet
	if hasBody {
		bodyReader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return nil, err
	}
	h.applyHeaders(req, hasBody)

	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	var root interface{}
	if err := json.Unmarshal(respBytes, &root); err != nil {
		return nil, fmt.Errorf("decode JSON response: %w", err)
	}
	return root, nil
}

func tagJSONPath(tag pluginsdk.Tag) string {
	if tag.Config != nil {
		if p, ok := tag.Config["jsonPath"].(string); ok && strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p)
		}
	}
	return strings.TrimSpace(tag.Address)
}

func (h *httpPollerInstance) ValidateTag(tag pluginsdk.Tag) error {
	path := tagJSONPath(tag)
	_, err := parseJSONPath(path)
	return err
}

func (h *httpPollerInstance) ReadTags(ctx context.Context, tags []pluginsdk.Tag) ([]pluginsdk.TagValue, error) {
	type reqKey struct {
		method string
		url    string
		body   string
	}
	type cacheEntry struct {
		root interface{}
		err  error
	}
	cache := make(map[reqKey]cacheEntry)
	now := time.Now()
	out := make([]pluginsdk.TagValue, 0, len(tags))

	var okCount, errCount int64
	var lastErr string
	anyOK := false

	for _, tag := range tags {
		tv := pluginsdk.TagValue{
			TagID: tag.ID,
			Name:  tag.Name,
			Time:  now,
		}
		pathStr := tagJSONPath(tag)
		segs, err := parseJSONPath(pathStr)
		if err != nil {
			tv.Quality = pluginsdk.QualityBad
			tv.Error = err.Error()
			errCount++
			lastErr = tv.Error
			out = append(out, tv)
			continue
		}
		ep := ""
		if tag.Config != nil {
			if v, ok := tag.Config["endpoint"].(string); ok {
				ep = v
			}
		}
		targetURL, err := h.resolveURL(ep)
		if err != nil {
			tv.Quality = pluginsdk.QualityBad
			tv.Error = err.Error()
			errCount++
			lastErr = tv.Error
			out = append(out, tv)
			continue
		}
		key := reqKey{method: h.method, url: targetURL, body: h.requestBody}
		entry, cached := cache[key]
		if !cached {
			root, fetchErr := h.fetchJSON(ctx, key.method, key.url, key.body)
			entry = cacheEntry{root: root, err: fetchErr}
			cache[key] = entry
		}
		if entry.err != nil {
			tv.Quality = pluginsdk.QualityBad
			tv.Error = entry.err.Error()
			errCount++
			lastErr = tv.Error
			out = append(out, tv)
			continue
		}
		rawVal, err := evalJSONPath(entry.root, segs)
		if err != nil {
			tv.Quality = pluginsdk.QualityBad
			tv.Error = err.Error()
			errCount++
			lastErr = tv.Error
			out = append(out, tv)
			continue
		}
		tv.Value = coerceValue(rawVal, tag.Type)
		tv.Quality = pluginsdk.QualityGood
		okCount++
		anyOK = true
		out = append(out, tv)
	}

	h.mu.Lock()
	h.okReads += okCount
	h.errReads += errCount
	h.lastTime = now
	if anyOK {
		h.connected = true
		if errCount == 0 {
			h.lastError = ""
		} else {
			h.lastError = lastErr
		}
	} else if errCount > 0 {
		h.connected = false
		h.lastError = lastErr
	}
	h.mu.Unlock()
	return out, nil
}

func (h *httpPollerInstance) WriteTag(ctx context.Context, tag pluginsdk.Tag, value interface{}) error {
	if strings.EqualFold(string(tag.Access), string(pluginsdk.AccessRO)) {
		return fmt.Errorf("tag %q is read-only", tag.Name)
	}
	writeEP := ""
	writeMethod := http.MethodPost
	writeTmpl := `{"name":"{{name}}","value":{{value}}}`
	if tag.Config != nil {
		if v, ok := tag.Config["writeEndpoint"].(string); ok && strings.TrimSpace(v) != "" {
			writeEP = v
		} else if v, ok := tag.Config["endpoint"].(string); ok && strings.TrimSpace(v) != "" {
			writeEP = v
		}
		if v, ok := tag.Config["writeMethod"].(string); ok && strings.TrimSpace(v) != "" {
			writeMethod = strings.ToUpper(strings.TrimSpace(v))
		}
		if v, ok := tag.Config["writeTemplate"].(string); ok && strings.TrimSpace(v) != "" {
			writeTmpl = v
		}
	}
	targetURL, err := h.resolveURL(writeEP)
	if err != nil {
		return err
	}
	valJSON, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("marshal write value: %w", err)
	}
	nameJSON, _ := json.Marshal(tag.Name)
	idJSON, _ := json.Marshal(tag.ID)
	nameUnquoted := strings.TrimSuffix(strings.TrimPrefix(string(nameJSON), `"`), `"`)
	idUnquoted := strings.TrimSuffix(strings.TrimPrefix(string(idJSON), `"`), `"`)

	rendered := strings.ReplaceAll(writeTmpl, "{{value}}", string(valJSON))
	rendered = strings.ReplaceAll(rendered, "{{name}}", nameUnquoted)
	rendered = strings.ReplaceAll(rendered, "{{tagId}}", idUnquoted)

	req, err := http.NewRequestWithContext(ctx, writeMethod, targetURL, bytes.NewBufferString(rendered))
	if err != nil {
		return err
	}
	h.applyHeaders(req, true)
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP write %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	h.mu.Lock()
	h.writes++
	h.lastTime = time.Now()
	h.connected = true
	h.mu.Unlock()
	return nil
}

func (h *httpPollerInstance) Status() pluginsdk.DriverStatus {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return pluginsdk.DriverStatus{
		Connected: h.connected,
		LastError: h.lastError,
		LastTime:  h.lastTime,
		Stats: map[string]int64{
			"ok.read":  h.okReads,
			"err":      h.errReads,
			"ok.write": h.writes,
		},
	}
}

func (h *httpPollerInstance) Close() error {
	h.client.CloseIdleConnections()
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

	err := pluginsdk.ServeDriver(context.Background(), func(_ context.Context, init pluginsdk.InstanceInit, _ pluginsdk.DriverHost) (pluginsdk.DriverInstance, error) {
		return newHTTPPollerInstance(init.Config)
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "south-http exited: %v\n", err)
		os.Exit(1)
	}
}
