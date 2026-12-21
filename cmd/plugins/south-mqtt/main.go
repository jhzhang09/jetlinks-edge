// Command south-mqtt is a jetlinks-edge-plugin/v2 southbound driver plugin that
// subscribes to MQTT topics, caches latest values for polling, pushes updates
// in subscribe mode, and optionally publishes write-backs.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/jhzhang09/jetlinks-edge/pkg/pluginsdk"
)

func buildManifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion: pluginsdk.ProtocolVersionV2,
		Kind:       pluginsdk.KindDriver,
		Command:    "./south-mqtt",
		Descriptor: pluginsdk.ExtensionDescriptor{
			Type:         "mqtt-sub",
			Name:         "MQTT Southbound Subscriber",
			Description:  "Subscribe to MQTT broker topics with wildcard matching, optional JSONPath extraction, push subscribe mode, and write-back publishing.",
			Version:      "1.0.0",
			Capabilities: []string{"polling", "subscribe", "read", "write", "validate-tag"},
			ConnectionSchema: []pluginsdk.ConfigField{
				{Key: "broker", Label: "Broker URL", Type: pluginsdk.ConfigFieldText, Required: true, Placeholder: "tcp://127.0.0.1:1883"},
				{Key: "clientId", Label: "Client ID", Type: pluginsdk.ConfigFieldText, Placeholder: "Optional auto-generated"},
				{Key: "username", Label: "Username", Type: pluginsdk.ConfigFieldText},
				{Key: "password", Label: "Password", Type: pluginsdk.ConfigFieldPassword},
				{
					Key:          "qos",
					Label:        "QoS",
					Type:         pluginsdk.ConfigFieldSelect,
					DefaultValue: 0,
					Options: []pluginsdk.ConfigOption{
						{Label: "QoS 0", Value: 0},
						{Label: "QoS 1", Value: 1},
					},
				},
				{Key: "keepAliveSec", Label: "KeepAlive (s)", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 30, Min: pluginsdk.Float64Ptr(5), Max: pluginsdk.Float64Ptr(300)},
				{Key: "staleAfterSec", Label: "Stale Timeout (s, 0=never)", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 0, Min: pluginsdk.Float64Ptr(0), Max: pluginsdk.Float64Ptr(86400)},
				{Key: "insecureSkipVerify", Label: "Skip TLS Verify", Type: pluginsdk.ConfigFieldBoolean, DefaultValue: false},
			},
			TagSchema: []pluginsdk.ConfigField{
				{Key: "topic", Label: "MQTT Topic / Filter", Type: pluginsdk.ConfigFieldText, Placeholder: "factory/line1/+/telemetry"},
				{Key: "jsonPath", Label: "JSON Path (optional)", Type: pluginsdk.ConfigFieldText, Placeholder: "data.temp"},
				{Key: "writeTopic", Label: "Write Topic", Type: pluginsdk.ConfigFieldText, Placeholder: "factory/line1/cmd"},
				{Key: "writeTemplate", Label: "Write Payload Template", Type: pluginsdk.ConfigFieldTextarea, DefaultValue: `{{value}}`},
			},
		},
	}
}

func mqttTopicMatches(filter, topic string) bool {
	if filter == "" {
		return false
	}
	if filter == topic {
		return true
	}
	fp := strings.Split(filter, "/")
	tp := strings.Split(topic, "/")
	for i := 0; i < len(fp); i++ {
		if fp[i] == "#" {
			return true
		}
		if i >= len(tp) {
			return false
		}
		if fp[i] != "+" && fp[i] != tp[i] {
			return false
		}
	}
	return len(fp) == len(tp)
}

type pathSegment struct {
	key      string
	index    int
	hasIndex bool
}

func parseJSONPath(raw string) ([]pathSegment, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if strings.HasPrefix(s, "$.") {
		s = s[2:]
	} else if s == "$" {
		return nil, errors.New("json path cannot be '$' alone")
	} else if strings.HasPrefix(s, "$[") {
		s = s[1:]
	}
	var segs []pathSegment
	i := 0
	for i < len(s) {
		if s[i] == '.' {
			i++
			if i >= len(s) {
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
		for i < len(s) && s[i] != '.' && s[i] != '[' {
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
	return segs, nil
}

func evalJSONPath(root interface{}, segs []pathSegment) (interface{}, error) {
	cur := root
	for _, seg := range segs {
		if seg.hasIndex {
			arr, ok := cur.([]interface{})
			if !ok {
				return nil, fmt.Errorf("expected array for [%d], got %T", seg.index, cur)
			}
			if seg.index >= len(arr) {
				return nil, fmt.Errorf("array index [%d] out of range", seg.index)
			}
			cur = arr[seg.index]
			continue
		}
		obj, ok := cur.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("expected object for %q, got %T", seg.key, cur)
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

func extractPayloadValue(payload []byte, jsonPath, dataType string) (interface{}, error) {
	if strings.TrimSpace(jsonPath) != "" {
		segs, err := parseJSONPath(jsonPath)
		if err != nil {
			return nil, err
		}
		var doc interface{}
		if err := json.Unmarshal(payload, &doc); err != nil {
			return nil, fmt.Errorf("decode JSON payload: %w", err)
		}
		val, err := evalJSONPath(doc, segs)
		if err != nil {
			return nil, err
		}
		return coerceValue(val, dataType), nil
	}

	raw := strings.TrimSpace(string(payload))
	if raw == "" {
		return "", nil
	}
	if b, err := strconv.ParseBool(raw); err == nil && (raw == "true" || raw == "false") {
		return coerceValue(b, dataType), nil
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil {
		return coerceValue(f, dataType), nil
	}
	return coerceValue(raw, dataType), nil
}

func tagTopic(tag pluginsdk.Tag) string {
	if tag.Config != nil {
		if t, ok := tag.Config["topic"].(string); ok && strings.TrimSpace(t) != "" {
			return strings.TrimSpace(t)
		}
	}
	return strings.TrimSpace(tag.Address)
}

func tagJSONPath(tag pluginsdk.Tag) string {
	if tag.Config != nil {
		if p, ok := tag.Config["jsonPath"].(string); ok {
			return strings.TrimSpace(p)
		}
	}
	return ""
}

type cachedSample struct {
	value pluginsdk.TagValue
	at    time.Time
}

type groupReg struct {
	mode string
	tags []pluginsdk.Tag
}

type mqttSubInstance struct {
	host       pluginsdk.DriverHost
	qos        byte
	staleAfter time.Duration
	broker     string
	clientID   string
	username   string
	password   string
	keepAlive  time.Duration
	insecure   bool

	mu         sync.RWMutex
	client     mqtt.Client
	connected  bool
	lastError  string
	lastTime   time.Time
	subscribed map[string]bool
	groups     map[string]groupReg
	cache      map[string]cachedSample
	rxCount    int64
	okReads    int64
	errReads   int64
	writes     int64
}

func newMQTTSubInstance(cfg map[string]interface{}, host pluginsdk.DriverHost) (*mqttSubInstance, error) {
	broker := strings.TrimSpace(strFromConfig(cfg, "broker"))
	if broker == "" {
		return nil, errors.New("config.broker is required")
	}
	qos := byte(intFromConfig(cfg, "qos", 0))
	if qos > 2 {
		qos = 0
	}
	keepAliveSec := intFromConfig(cfg, "keepAliveSec", 30)
	if keepAliveSec <= 0 {
		keepAliveSec = 30
	}
	staleSec := intFromConfig(cfg, "staleAfterSec", 0)
	if staleSec < 0 {
		staleSec = 0
	}
	clientID := strings.TrimSpace(strFromConfig(cfg, "clientId"))
	if clientID == "" {
		clientID = fmt.Sprintf("jetlinks-edge-sub-%d", time.Now().UnixNano())
	}
	insecure, _ := cfg["insecureSkipVerify"].(bool)

	return &mqttSubInstance{
		host:       host,
		qos:        qos,
		staleAfter: time.Duration(staleSec) * time.Second,
		broker:     broker,
		clientID:   clientID,
		username:   strFromConfig(cfg, "username"),
		password:   strFromConfig(cfg, "password"),
		keepAlive:  time.Duration(keepAliveSec) * time.Second,
		insecure:   insecure,
		subscribed: make(map[string]bool),
		groups:     make(map[string]groupReg),
		cache:      make(map[string]cachedSample),
	}, nil
}

func (m *mqttSubInstance) connect(ctx context.Context) error {
	opts := mqtt.NewClientOptions().
		AddBroker(m.broker).
		SetClientID(m.clientID).
		SetKeepAlive(m.keepAlive).
		SetAutoReconnect(true).
		SetCleanSession(true)
	if m.username != "" {
		opts.SetUsername(m.username)
		opts.SetPassword(m.password)
	}
	if m.insecure {
		opts.SetTLSConfig(&tls.Config{InsecureSkipVerify: true}) // #nosec G402 -- explicit opt-in via plugin config
	}
	opts.OnConnect = func(c mqtt.Client) {
		m.mu.Lock()
		m.connected = true
		m.lastError = ""
		topics := make([]string, 0, len(m.subscribed))
		for t := range m.subscribed {
			topics = append(topics, t)
		}
		m.mu.Unlock()
		for _, topic := range topics {
			c.Subscribe(topic, m.qos, m.onMQTTMessage)
		}
	}
	opts.OnConnectionLost = func(_ mqtt.Client, err error) {
		m.mu.Lock()
		m.connected = false
		if err != nil {
			m.lastError = err.Error()
		}
		m.mu.Unlock()
	}

	c := mqtt.NewClient(opts)
	token := c.Connect()
	select {
	case <-token.Done():
		if err := token.Error(); err != nil {
			m.mu.Lock()
			m.lastError = err.Error()
			m.mu.Unlock()
			return err
		}
	case <-ctx.Done():
		return ctx.Err()
	}

	m.mu.Lock()
	m.client = c
	m.connected = true
	m.lastError = ""
	m.mu.Unlock()
	return nil
}

func (m *mqttSubInstance) onMQTTMessage(_ mqtt.Client, msg mqtt.Message) {
	m.handleIncomingMessage(msg.Topic(), msg.Payload(), time.Now())
}

func (m *mqttSubInstance) handleIncomingMessage(topic string, payload []byte, now time.Time) {
	type pushBatch struct {
		groupID string
		values  []pluginsdk.TagValue
	}
	var pushes []pushBatch

	m.mu.Lock()
	m.rxCount++
	m.lastTime = now
	for gid, gr := range m.groups {
		var matchedVals []pluginsdk.TagValue
		for _, tag := range gr.tags {
			filter := tagTopic(tag)
			if !mqttTopicMatches(filter, topic) {
				continue
			}
			val, err := extractPayloadValue(payload, tagJSONPath(tag), tag.Type)
			tv := pluginsdk.TagValue{
				TagID: tag.ID,
				Name:  tag.Name,
				Time:  now,
			}
			if err != nil {
				tv.Quality = pluginsdk.QualityBad
				tv.Error = err.Error()
			} else {
				tv.Value = val
				tv.Quality = pluginsdk.QualityGood
			}
			m.cache[tag.ID] = cachedSample{value: tv, at: now}
			if strings.EqualFold(gr.mode, "subscribe") {
				matchedVals = append(matchedVals, tv)
			}
		}
		if len(matchedVals) > 0 {
			pushes = append(pushes, pushBatch{groupID: gid, values: matchedVals})
		}
	}
	m.mu.Unlock()

	if m.host != nil {
		for _, p := range pushes {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = m.host.PushValues(ctx, p.groupID, p.values)
			cancel()
		}
	}
}

func (m *mqttSubInstance) ensureSubscribed(topics []string) {
	m.mu.Lock()
	c := m.client
	var toSub []string
	for _, topic := range topics {
		if topic == "" || m.subscribed[topic] {
			continue
		}
		m.subscribed[topic] = true
		toSub = append(toSub, topic)
	}
	m.mu.Unlock()

	if c != nil && c.IsConnected() {
		for _, topic := range toSub {
			c.Subscribe(topic, m.qos, m.onMQTTMessage)
		}
	}
}

func (m *mqttSubInstance) ValidateTag(tag pluginsdk.Tag) error {
	topic := tagTopic(tag)
	if topic == "" {
		return errors.New("mqtt topic or tag.address is required")
	}
	if _, err := parseJSONPath(tagJSONPath(tag)); err != nil {
		return err
	}
	return nil
}

func (m *mqttSubInstance) SyncGroup(_ context.Context, group pluginsdk.Group, tags []pluginsdk.Tag) error {
	topics := make([]string, 0, len(tags))
	for _, tag := range tags {
		if t := tagTopic(tag); t != "" {
			topics = append(topics, t)
		}
	}
	m.mu.Lock()
	m.groups[group.ID] = groupReg{
		mode: group.Mode,
		tags: append([]pluginsdk.Tag(nil), tags...),
	}
	m.mu.Unlock()
	m.ensureSubscribed(topics)
	return nil
}

func (m *mqttSubInstance) RemoveGroup(_ context.Context, groupID string) error {
	m.mu.Lock()
	delete(m.groups, groupID)
	m.mu.Unlock()
	return nil
}

func (m *mqttSubInstance) ReadTags(_ context.Context, tags []pluginsdk.Tag) ([]pluginsdk.TagValue, error) {
	topics := make([]string, 0, len(tags))
	for _, tag := range tags {
		if t := tagTopic(tag); t != "" {
			topics = append(topics, t)
		}
	}
	m.ensureSubscribed(topics)

	now := time.Now()
	out := make([]pluginsdk.TagValue, 0, len(tags))
	var okCount, errCount int64

	m.mu.Lock()
	// Ensure polling tags are discoverable by handleIncomingMessage even if SyncGroup wasn't called.
	if len(tags) > 0 {
		if _, exists := m.groups["__poll__"]; !exists {
			m.groups["__poll__"] = groupReg{mode: "poll", tags: append([]pluginsdk.Tag(nil), tags...)}
		}
	}
	for _, tag := range tags {
		entry, ok := m.cache[tag.ID]
		if !ok {
			out = append(out, pluginsdk.TagValue{
				TagID:   tag.ID,
				Name:    tag.Name,
				Quality: pluginsdk.QualityBad,
				Time:    now,
				Error:   "no MQTT message received yet",
			})
			errCount++
			continue
		}
		if m.staleAfter > 0 && now.Sub(entry.at) > m.staleAfter {
			out = append(out, pluginsdk.TagValue{
				TagID:   tag.ID,
				Name:    tag.Name,
				Value:   entry.value.Value,
				Quality: pluginsdk.QualityBad,
				Time:    entry.value.Time,
				Error:   "cached MQTT value expired",
			})
			errCount++
			continue
		}
		out = append(out, entry.value)
		if entry.value.Quality == pluginsdk.QualityGood {
			okCount++
		} else {
			errCount++
		}
	}
	m.okReads += okCount
	m.errReads += errCount
	m.lastTime = now
	m.mu.Unlock()
	return out, nil
}

func (m *mqttSubInstance) WriteTag(ctx context.Context, tag pluginsdk.Tag, value interface{}) error {
	if strings.EqualFold(string(tag.Access), string(pluginsdk.AccessRO)) {
		return fmt.Errorf("tag %q is read-only", tag.Name)
	}
	writeTopic := ""
	writeTmpl := "{{value}}"
	if tag.Config != nil {
		if wt, ok := tag.Config["writeTopic"].(string); ok {
			writeTopic = strings.TrimSpace(wt)
		}
		if tpl, ok := tag.Config["writeTemplate"].(string); ok && strings.TrimSpace(tpl) != "" {
			writeTmpl = tpl
		}
	}
	if writeTopic == "" {
		return fmt.Errorf("tag %q has no writeTopic configured", tag.Name)
	}
	payload, err := renderWriteTemplate(writeTmpl, tag, value)
	if err != nil {
		return err
	}

	m.mu.RLock()
	c := m.client
	m.mu.RUnlock()
	if c == nil || !c.IsConnected() {
		return errors.New("mqtt broker is not connected")
	}

	token := c.Publish(writeTopic, m.qos, false, payload)
	select {
	case <-token.Done():
		if err := token.Error(); err != nil {
			return err
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	m.mu.Lock()
	m.writes++
	m.lastTime = time.Now()
	m.mu.Unlock()
	return nil
}

func renderWriteTemplate(tmpl string, tag pluginsdk.Tag, value interface{}) (string, error) {
	valJSON, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	out := strings.ReplaceAll(tmpl, "{{value}}", string(valJSON))
	out = strings.ReplaceAll(out, "{{name}}", tag.Name)
	out = strings.ReplaceAll(out, "{{tagId}}", tag.ID)
	return out, nil
}

func (m *mqttSubInstance) Status() pluginsdk.DriverStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return pluginsdk.DriverStatus{
		Connected: m.connected,
		LastError: m.lastError,
		LastTime:  m.lastTime,
		Stats: map[string]int64{
			"rx":       m.rxCount,
			"ok.read":  m.okReads,
			"err":      m.errReads,
			"ok.write": m.writes,
		},
	}
}

func (m *mqttSubInstance) Close() error {
	m.mu.Lock()
	c := m.client
	m.client = nil
	m.connected = false
	m.mu.Unlock()
	if c != nil {
		c.Disconnect(250)
	}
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

	err := pluginsdk.ServeDriver(context.Background(), func(ctx context.Context, init pluginsdk.InstanceInit, host pluginsdk.DriverHost) (pluginsdk.DriverInstance, error) {
		inst, err := newMQTTSubInstance(init.Config, host)
		if err != nil {
			return nil, err
		}
		_ = inst.connect(ctx)
		return inst, nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "south-mqtt exited: %v\n", err)
		os.Exit(1)
	}
}
