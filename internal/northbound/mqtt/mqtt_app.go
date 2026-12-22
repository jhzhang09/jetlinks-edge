// Package mqtt 实现把边缘网关的数据上送到通用的 MQTT Broker，并接收下行控制指令。
// @author jhzhang
// @date 2026-06-13
package mqtt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/northbound/mqtttls"
)

// DriverName 通用 MQTT 北向应用驱动名。
const DriverName = "generic-mqtt"

const mqttOperationTimeout = 10 * time.Second

// AppConfig 通用 MQTT 北向配置。
type AppConfig struct {
	Broker        string `json:"broker"`        // 示例: tcp://127.0.0.1:1883 或 tls://broker:8883
	ClientID      string `json:"clientId"`      // 客户端标识符，如留空，将使用随机 ID
	Username      string `json:"username"`      // 用户名（可选）
	Password      string `json:"password"`      // 密码（可选）
	CleanSession  bool   `json:"cleanSession"`  // 默认 true
	KeepAlive     int    `json:"keepAlive"`     // keepalive 时间（秒），默认 30
	UploadTopic   string `json:"uploadTopic"`   // 属性上送主题，支持 {appId}, {groupId}, {deviceId} 占位符
	WriteTopic    string `json:"writeTopic"`    // 下行控制订阅主题，支持 {appId}, {groupId}, {deviceId} 占位符
	PayloadFormat string `json:"payloadFormat"` // 上送载荷格式: values (默认) 或 tags
	QoS           byte   `json:"qos"`           // MQTT 交付等级，0=最多一次，1=至少一次
	mqtttls.Config
}

type app struct {
	appID           string
	cfg             AppConfig
	client          mqtt.Client
	groups          map[string]*core.Group
	bindings        map[string]core.GroupNorthAppBinding
	commandExecutor core.NorthCommandExecutor
	statusProvider  core.GroupStatusProvider
	ctx             context.Context
	cancel          context.CancelFunc
	startTime       time.Time

	reconnecting   bool
	reconnectMu    sync.Mutex
	mu             sync.RWMutex
	commandSem     chan struct{}
	commandMu      sync.Mutex
	commandWG      sync.WaitGroup
	lifecycleWG    sync.WaitGroup
	closing        bool
	published      atomic.Int64
	publishFailed  atomic.Int64
	dropped        atomic.Int64
	commandDropped atomic.Int64
}

// NewApp 通用 MQTT 北向应用工厂方法。
func NewApp(ctx context.Context, appID string, cfg core.NorthAppConfig) (core.NorthHandler, error) {
	ac, err := parseAppConfig(cfg.Config)
	if err != nil {
		return nil, err
	}
	if ac.KeepAlive == 0 {
		ac.KeepAlive = 30
	}
	if ac.ClientID == "" {
		ac.ClientID = "edge-mqtt-" + appID
	}
	if ac.UploadTopic == "" {
		ac.UploadTopic = "/edge/" + appID + "/upload"
	}

	appCtx, cancel := context.WithCancel(ctx)
	a := &app{
		appID:           appID,
		cfg:             ac,
		groups:          map[string]*core.Group{},
		bindings:        map[string]core.GroupNorthAppBinding{},
		commandExecutor: cfg.CommandExecutor,
		statusProvider:  cfg.GroupStatusProvider,
		ctx:             appCtx,
		cancel:          cancel,
		startTime:       time.Now(),
		commandSem:      make(chan struct{}, 4),
	}

	if !a.connectWithTimeout(3 * time.Second) {
		a.startReconnectLoop()
	}

	return a, nil
}

// Register 注册通用 MQTT 插件工厂。
func Register(r *core.NorthRegistry) {
	r.RegisterExtension(Descriptor(), NewApp)
}

// Descriptor 返回通用 MQTT 驱动描述符，用于前端动态生成配置界面。
func Descriptor() core.ExtensionDescriptor {
	return core.ExtensionDescriptor{
		Type:         DriverName,
		Name:         "Generic MQTT",
		Description:  "将采集数据上送到通用 MQTT Broker（支持按采集组和北向应用自定义主题及下行控制）",
		Version:      "1.0.0",
		Capabilities: []string{"report", "read-command", "write-command", "shared-connection"},
		ConfigSchema: append([]core.ConfigField{
			{Key: "broker", Label: "Broker 地址", Type: core.ConfigFieldText, Required: true, DefaultValue: "tcp://127.0.0.1:1883", Placeholder: "tcp://127.0.0.1:1883 或 tls://broker:8883"},
			{Key: "clientId", Label: "Client ID", Type: core.ConfigFieldText, Required: false, Placeholder: "留空时默认按应用ID生成"},
			{Key: "username", Label: "用户名", Type: core.ConfigFieldText, Required: false},
			{Key: "password", Label: "密码", Type: core.ConfigFieldPassword, Required: false},
			{Key: "cleanSession", Label: "清理会话", Type: core.ConfigFieldBoolean, DefaultValue: true},
			{Key: "keepAlive", Label: "Keep Alive（秒）", Type: core.ConfigFieldNumber, DefaultValue: 30, Min: mqttNumberPointer(5), Max: mqttNumberPointer(3600)},
			{Key: "uploadTopic", Label: "上送主题", Type: core.ConfigFieldText, Required: true, DefaultValue: "/edge/{appId}/upload", Placeholder: "/edge/{appId}/upload"},
			{Key: "writeTopic", Label: "指令下发订阅主题", Type: core.ConfigFieldText, Required: false, Placeholder: "可选，如 /edge/{appId}/{groupId}/write"},
			{Key: "payloadFormat", Label: "上送载荷格式", Type: core.ConfigFieldSelect, DefaultValue: "values", Options: []core.ConfigOption{{Label: "values (键值对象)", Value: "values"}, {Label: "tags (点位列表)", Value: "tags"}}},
			{Key: "qos", Label: "QoS", Type: core.ConfigFieldSelect, DefaultValue: 0, Options: []core.ConfigOption{{Label: "0 - 最多一次", Value: 0}, {Label: "1 - 至少一次", Value: 1}}},
		}, mqtttls.ConfigFields()...),
		BindingSchema: []core.ConfigField{
			{Key: "uploadTopic", Label: "覆盖上送主题", Type: core.ConfigFieldText, Required: false, Placeholder: "留空则使用应用默认上送主题，支持 {appId}/{groupId}/{deviceId}"},
			{Key: "writeTopic", Label: "覆盖下行控制主题", Type: core.ConfigFieldText, Required: false, Placeholder: "可选，如 /edge/{appId}/{groupId}/write"},
			{Key: "payloadFormat", Label: "覆盖载荷格式", Type: core.ConfigFieldSelect, Options: []core.ConfigOption{{Label: "values (键值对象)", Value: "values"}, {Label: "tags (点位列表)", Value: "tags"}}},
			{Key: "qos", Label: "覆盖 QoS", Type: core.ConfigFieldSelect, Options: []core.ConfigOption{{Label: "0 - 最多一次", Value: 0}, {Label: "1 - 至少一次", Value: 1}}},
		},
	}
}

func mqttNumberPointer(value float64) *float64 {
	return &value
}

func parseAppConfig(m map[string]interface{}) (AppConfig, error) {
	cfg := AppConfig{
		CleanSession:  true,
		KeepAlive:     30,
		PayloadFormat: "values",
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return cfg, fmt.Errorf("generic-mqtt: encode config: %w", err)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("generic-mqtt: decode config: %w", err)
	}
	if cfg.Broker == "" {
		return cfg, fmt.Errorf("generic-mqtt: broker is required")
	}
	cfg.PayloadFormat = strings.ToLower(strings.TrimSpace(cfg.PayloadFormat))
	if cfg.PayloadFormat == "" {
		cfg.PayloadFormat = "values"
	}
	if cfg.PayloadFormat != "values" && cfg.PayloadFormat != "tags" {
		return cfg, fmt.Errorf("generic-mqtt: payloadFormat must be values or tags")
	}
	if cfg.QoS > 1 {
		return cfg, fmt.Errorf("generic-mqtt: qos must be 0 or 1")
	}
	if err := mqtttls.Validate(cfg.Broker, cfg.Config); err != nil {
		return cfg, fmt.Errorf("generic-mqtt: %w", err)
	}
	return cfg, nil
}

func (a *app) buildOptions(timeout time.Duration) *mqtt.ClientOptions {
	opts := mqtt.NewClientOptions()
	opts.AddBroker(a.cfg.Broker)
	opts.SetClientID(a.cfg.ClientID)
	opts.SetCleanSession(a.cfg.CleanSession)
	opts.SetKeepAlive(time.Duration(a.cfg.KeepAlive) * time.Second)
	if a.cfg.Username != "" {
		opts.SetUsername(a.cfg.Username)
	}
	if a.cfg.Password != "" {
		opts.SetPassword(a.cfg.Password)
	}
	if tlsCfg, err := mqtttls.BuildTLSConfig(a.cfg.Broker, a.cfg.Config); err != nil {
		zap.L().Warn("generic-mqtt: build TLS config failed", zap.String("appId", a.appID), zap.Error(err))
	} else if tlsCfg != nil {
		opts.SetTLSConfig(tlsCfg)
	}
	opts.SetConnectTimeout(timeout)
	opts.SetOnConnectHandler(a.onConnect)
	opts.SetConnectionLostHandler(func(c mqtt.Client, err error) {
		zap.L().Warn("generic-mqtt: connection lost", zap.String("appId", a.appID), zap.Error(err))
		a.startReconnectLoop()
	})
	return opts
}

// connectWithTimeout 尝试同步连接。
func (a *app) connectWithTimeout(timeout time.Duration) bool {
	opts := a.buildOptions(timeout)

	client := mqtt.NewClient(opts)
	token := client.Connect()
	if token.WaitTimeout(timeout) && token.Error() == nil {
		a.mu.Lock()
		old := a.client
		a.client = client
		a.mu.Unlock()
		if old != nil && old != client {
			old.Disconnect(250)
		}
		zap.L().Info("generic-mqtt: connected successfully", zap.String("appId", a.appID), zap.String("broker", a.cfg.Broker))
		return true
	}
	err := token.Error()
	if err == nil {
		err = errors.New("connection timeout")
	}
	client.Disconnect(0)
	zap.L().Warn("generic-mqtt: failed to connect", zap.String("appId", a.appID), zap.Error(err))
	return false
}

func (a *app) startReconnectLoop() {
	select {
	case <-a.ctx.Done():
		return
	default:
	}
	a.reconnectMu.Lock()
	if a.reconnecting {
		a.reconnectMu.Unlock()
		return
	}
	a.reconnecting = true
	a.reconnectMu.Unlock()

	a.commandMu.Lock()
	if a.closing {
		a.commandMu.Unlock()
		a.reconnectMu.Lock()
		a.reconnecting = false
		a.reconnectMu.Unlock()
		return
	}
	a.lifecycleWG.Add(1)
	a.commandMu.Unlock()
	go func() {
		defer a.lifecycleWG.Done()
		defer func() {
			a.reconnectMu.Lock()
			a.reconnecting = false
			a.reconnectMu.Unlock()
		}()

		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-a.ctx.Done():
				return
			case <-ticker.C:
				a.mu.RLock()
				c := a.client
				a.mu.RUnlock()
				if c != nil && c.IsConnected() {
					return
				}
				zap.L().Info("generic-mqtt: reconnecting...", zap.String("appId", a.appID))
				if a.connectWithTimeout(5 * time.Second) {
					return
				}
			}
		}
	}()
}

// onConnect 成功连接后的处理（例如自动订阅下行控制主题）。
func (a *app) onConnect(c mqtt.Client) {
	if a.cfg.WriteTopic != "" {
		topic := resolveWriteSubscribeTopic(a.cfg.WriteTopic, a.appID)
		if err := waitMQTTToken(a.ctx, c.Subscribe(topic, a.cfg.QoS, a.onMessageReceived)); err != nil {
			zap.L().Error("generic-mqtt: failed to subscribe to write topic", zap.String("topic", topic), zap.Error(err))
		} else {
			zap.L().Info("generic-mqtt: subscribed to write topic", zap.String("topic", topic))
		}
	}

	a.mu.RLock()
	type subTarget struct {
		topic string
		qos   byte
	}
	var targets []subTarget
	for groupID, binding := range a.bindings {
		wt := strings.TrimSpace(mqttBindingString(binding.Config["writeTopic"]))
		if wt == "" {
			continue
		}
		deviceID := ""
		if g := a.groups[groupID]; g != nil {
			deviceID = g.Device.DeviceID
		}
		resolved := resolveBindingWriteSubscribeTopic(wt, a.appID, groupID, deviceID)
		targets = append(targets, subTarget{topic: resolved, qos: a.resolveQoS(binding.Config)})
	}
	a.mu.RUnlock()

	for _, tgt := range targets {
		if err := waitMQTTToken(a.ctx, c.Subscribe(tgt.topic, tgt.qos, a.onMessageReceived)); err != nil {
			zap.L().Error("generic-mqtt: failed to subscribe binding write topic", zap.String("topic", tgt.topic), zap.Error(err))
		}
	}
}

func resolveBindingWriteSubscribeTopic(template, appID, groupID, deviceID string) string {
	topic := strings.ReplaceAll(template, "{appId}", appID)
	if groupID != "" {
		topic = strings.ReplaceAll(topic, "{groupId}", groupID)
	} else {
		topic = strings.ReplaceAll(topic, "{groupId}", "+")
	}
	if deviceID != "" {
		topic = strings.ReplaceAll(topic, "{deviceId}", deviceID)
	} else {
		topic = strings.ReplaceAll(topic, "{deviceId}", "+")
	}
	return topic
}

func resolveWriteSubscribeTopic(template, appID string) string {
	topic := strings.ReplaceAll(template, "{appId}", appID)
	topic = strings.ReplaceAll(topic, "{groupId}", "+")
	topic = strings.ReplaceAll(topic, "{deviceId}", "+")
	return topic
}

func extractTopicTokens(template, appID, actualTopic string) (groupID, deviceID string) {
	if template == "" || actualTopic == "" {
		return "", ""
	}
	resolved := strings.ReplaceAll(template, "{appId}", appID)
	tplParts := strings.Split(resolved, "/")
	actParts := strings.Split(actualTopic, "/")
	if len(tplParts) != len(actParts) {
		return "", ""
	}
	for i, seg := range tplParts {
		switch seg {
		case "{groupId}":
			groupID = actParts[i]
		case "{deviceId}":
			deviceID = actParts[i]
		}
	}
	return groupID, deviceID
}

func (a *app) findGroupIDByDevice(deviceID string) string {
	if deviceID == "" {
		return ""
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	for id, g := range a.groups {
		if g != nil && g.Device.DeviceID == deviceID {
			return id
		}
	}
	return ""
}

func parseInboundCommand(template, appID, incomingTopic string, raw []byte, resolveDevice func(string) string) (core.NorthCommand, error) {
	var body struct {
		ID         string          `json:"id"`
		MessageID  string          `json:"messageId"`
		Type       string          `json:"type"`
		Action     string          `json:"action"`
		GroupID    string          `json:"groupId"`
		DeviceID   string          `json:"deviceId"`
		Tag        string          `json:"tag"`
		Value      interface{}     `json:"value"`
		Tags       []string        `json:"tags"`
		Properties json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return core.NorthCommand{}, err
	}

	topicGroupID, topicDeviceID := extractTopicTokens(template, appID, incomingTopic)
	groupID := body.GroupID
	if groupID == "" {
		groupID = topicGroupID
	}
	deviceID := body.DeviceID
	if deviceID == "" {
		deviceID = topicDeviceID
	}
	if groupID == "" && deviceID != "" && resolveDevice != nil {
		groupID = resolveDevice(deviceID)
	}

	cmdID := body.MessageID
	if cmdID == "" {
		cmdID = body.ID
	}
	if cmdID == "" {
		cmdID = uuid.NewString()
	}

	action := strings.ToLower(strings.TrimSpace(body.Type))
	if action == "" {
		action = strings.ToLower(strings.TrimSpace(body.Action))
	}

	cmd := core.NorthCommand{
		ID:       cmdID,
		GroupID:  groupID,
		DeviceID: deviceID,
	}

	isRead := action == "read" || action == "read-property"
	if !isRead && action == "" {
		trimmed := strings.TrimSpace(string(body.Properties))
		if len(body.Tags) > 0 || (len(trimmed) > 0 && trimmed[0] == '[') {
			isRead = true
		}
	}

	if isRead {
		cmd.Type = "read-property"
		var propList []string
		if len(body.Tags) > 0 {
			propList = append(propList, body.Tags...)
		} else if len(body.Properties) > 0 && string(body.Properties) != "null" {
			if err := json.Unmarshal(body.Properties, &propList); err != nil {
				return core.NorthCommand{}, fmt.Errorf("generic-mqtt: invalid read properties list: %w", err)
			}
		} else if body.Tag != "" {
			propList = []string{body.Tag}
		}
		payload := map[string]interface{}{}
		if len(propList) > 0 {
			payload["properties"] = propList
		}
		cmd.Payload = payload
		return cmd, nil
	}

	cmd.Type = "write-property"
	if len(body.Properties) > 0 && string(body.Properties) != "null" {
		var propsMap map[string]interface{}
		if err := json.Unmarshal(body.Properties, &propsMap); err != nil {
			return core.NorthCommand{}, fmt.Errorf("generic-mqtt: invalid write properties map: %w", err)
		}
		cmd.Payload = map[string]interface{}{"properties": propsMap}
		return cmd, nil
	}
	if body.Tag != "" {
		cmd.Payload = map[string]interface{}{"properties": map[string]interface{}{body.Tag: body.Value}}
		return cmd, nil
	}
	return core.NorthCommand{}, errors.New("generic-mqtt: invalid command payload content")
}

// onMessageReceived 处理接收到的下行 MQTT 消息。
func (a *app) onMessageReceived(c mqtt.Client, m mqtt.Message) {
	template := a.matchWriteTemplate(m.Topic())
	cmd, err := parseInboundCommand(template, a.appID, m.Topic(), m.Payload(), a.findGroupIDByDevice)
	if err != nil {
		zap.L().Warn("generic-mqtt: ignore inbound command", zap.String("payload", string(m.Payload())), zap.Error(err))
		return
	}

	// 以有界并发执行指令，避免异常流量无限创建 goroutine。
	select {
	case a.commandSem <- struct{}{}:
		a.commandMu.Lock()
		if a.closing {
			a.commandMu.Unlock()
			<-a.commandSem
			return
		}
		a.commandWG.Add(1)
		a.commandMu.Unlock()
		replyTopic := m.Topic() + "/reply"
		go func() {
			defer a.commandWG.Done()
			defer func() { <-a.commandSem }()
			reply, err := a.OnCommand(a.ctx, cmd)
			if err != nil {
				zap.L().Error("generic-mqtt: execute command failed", zap.Error(err))
				return
			}
			// 回复发布到 writeTopic + "/reply"
			replyPayload, err := json.Marshal(reply)
			if err != nil {
				a.publishFailed.Add(1)
				zap.L().Error("generic-mqtt: encode command reply failed", zap.Error(err))
				return
			}
			if err := waitMQTTToken(a.ctx, c.Publish(replyTopic, a.resolveBindingQoSForGroup(cmd.GroupID), false, replyPayload)); err != nil {
				a.publishFailed.Add(1)
				zap.L().Error("generic-mqtt: publish command reply failed", zap.Error(err))
			}
		}()
	default:
		a.commandDropped.Add(1)
		zap.L().Warn("generic-mqtt: command concurrency limit reached, dropping command")
	}
}

func (a *app) matchWriteTemplate(actualTopic string) string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for groupID, binding := range a.bindings {
		wt := strings.TrimSpace(mqttBindingString(binding.Config["writeTopic"]))
		if wt == "" {
			continue
		}
		deviceID := ""
		if g := a.groups[groupID]; g != nil {
			deviceID = g.Device.DeviceID
		}
		if resolveBindingWriteSubscribeTopic(wt, a.appID, groupID, deviceID) == actualTopic {
			return wt
		}
		if gid, _ := extractTopicTokens(wt, a.appID, actualTopic); gid != "" && gid == groupID {
			return wt
		}
	}
	return a.cfg.WriteTopic
}

func (a *app) resolveBindingQoSForGroup(groupID string) byte {
	if groupID == "" {
		return a.cfg.QoS
	}
	a.mu.RLock()
	binding, ok := a.bindings[groupID]
	a.mu.RUnlock()
	if !ok {
		return a.cfg.QoS
	}
	return a.resolveQoS(binding.Config)
}

func mqttBindingString(v interface{}) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func (a *app) resolveUploadTopic(msg core.NorthMessage) string {
	topic := a.cfg.UploadTopic
	if v := strings.TrimSpace(mqttBindingString(msg.BindingConfig["uploadTopic"])); v != "" {
		topic = v
	}
	topic = strings.ReplaceAll(topic, "{appId}", a.appID)
	topic = strings.ReplaceAll(topic, "{groupId}", msg.GroupID)
	topic = strings.ReplaceAll(topic, "{deviceId}", msg.DeviceID)
	topic = strings.ReplaceAll(topic, "{productId}", msg.ProductID)
	return topic
}

func (a *app) resolvePayloadFormat(bindingCfg map[string]interface{}) string {
	pf := strings.TrimSpace(mqttBindingString(bindingCfg["payloadFormat"]))
	if pf == "values" || pf == "tags" {
		return pf
	}
	return a.cfg.PayloadFormat
}

func (a *app) resolveQoS(bindingCfg map[string]interface{}) byte {
	if bindingCfg != nil {
		switch v := bindingCfg["qos"].(type) {
		case byte:
			if v == 0 || v == 1 {
				return v
			}
		case int:
			if v == 0 || v == 1 {
				return byte(v)
			}
		case int64:
			if v == 0 || v == 1 {
				return byte(v)
			}
		case float64:
			if v == 0 || v == 1 {
				return byte(v)
			}
		}
	}
	return a.cfg.QoS
}

func (a *app) buildUploadPayload(msg core.NorthMessage) ([]byte, error) {
	body := map[string]interface{}{
		"appId":     a.appID,
		"groupId":   msg.GroupID,
		"deviceId":  msg.DeviceID,
		"timestamp": msg.Timestamp.UnixMilli(),
	}
	if strings.EqualFold(msg.Type, "event") {
		body["type"] = "event"
		body["event"] = msg.Payload["event"]
		body["data"] = msg.Payload["data"]
		return json.Marshal(body)
	}
	if a.resolvePayloadFormat(msg.BindingConfig) == "tags" {
		if rawTags, exists := msg.Payload["tags"]; exists && rawTags != nil {
			body["tags"] = rawTags
		} else {
			tagList := make([]map[string]interface{}, 0)
			if props, ok := msg.Payload["properties"].(map[string]interface{}); ok {
				for k, v := range props {
					tagList = append(tagList, map[string]interface{}{
						"name":    k,
						"value":   v,
						"quality": core.QualityGood,
					})
				}
			}
			body["tags"] = tagList
		}
	} else {
		body["values"] = msg.Payload["properties"]
	}
	return json.Marshal(body)
}

// OnMessage 将采集到的数据发送至通用的 MQTT uploadTopic。
func (a *app) OnMessage(ctx context.Context, msg core.NorthMessage) error {
	a.mu.RLock()
	c := a.client
	a.mu.RUnlock()

	if c == nil || !c.IsConnected() {
		a.dropped.Add(1)
		return errors.New("generic-mqtt: broker is not connected; report dropped")
	}

	topic := a.resolveUploadTopic(msg)

	payload, err := a.buildUploadPayload(msg)
	if err != nil {
		a.publishFailed.Add(1)
		return fmt.Errorf("generic-mqtt encode report: %w", err)
	}

	if err := waitMQTTToken(ctx, c.Publish(topic, a.resolveQoS(msg.BindingConfig), false, payload)); err != nil {
		a.publishFailed.Add(1)
		return fmt.Errorf("generic-mqtt publish failed: %w", err)
	}
	a.published.Add(1)
	return nil
}

// OnCommand 执行平台下发的写指令。
func (a *app) OnCommand(ctx context.Context, cmd core.NorthCommand) (core.NorthCommandReply, error) {
	if a.commandExecutor == nil {
		return core.NorthCommandReply{ID: cmd.ID, Code: 503, Message: "command executor unavailable"}, nil
	}
	return a.commandExecutor(ctx, cmd)
}

var _ core.BindingAwareNorth = (*app)(nil)

// RegisterBinding 实现 core.BindingAwareNorth，记录每绑定自定义配置并订阅自定义 writeTopic。
func (a *app) RegisterBinding(g *core.Group, binding core.GroupNorthAppBinding) bool {
	if g == nil {
		return false
	}
	a.mu.Lock()
	a.groups[g.ID] = g
	a.bindings[g.ID] = binding
	c := a.client
	a.mu.Unlock()

	if wt := strings.TrimSpace(mqttBindingString(binding.Config["writeTopic"])); wt != "" && c != nil && c.IsConnected() {
		topic := resolveBindingWriteSubscribeTopic(wt, a.appID, g.ID, g.Device.DeviceID)
		if err := waitMQTTToken(a.ctx, c.Subscribe(topic, a.resolveQoS(binding.Config), a.onMessageReceived)); err != nil {
			zap.L().Warn("generic-mqtt: subscribe binding write topic failed", zap.String("topic", topic), zap.Error(err))
		}
	}
	zap.L().Info("generic-mqtt: registered binding to northbound app", zap.String("groupId", g.ID), zap.String("appId", a.appID))
	return true
}

// DeregisterBinding 实现 core.BindingAwareNorth。
func (a *app) DeregisterBinding(g *core.Group, binding core.GroupNorthAppBinding) {
	if g == nil {
		return
	}
	a.mu.Lock()
	prev, had := a.bindings[g.ID]
	delete(a.bindings, g.ID)
	delete(a.groups, g.ID)
	c := a.client
	a.mu.Unlock()

	wt := strings.TrimSpace(mqttBindingString(binding.Config["writeTopic"]))
	if wt == "" && had {
		wt = strings.TrimSpace(mqttBindingString(prev.Config["writeTopic"]))
	}
	if wt != "" && c != nil && c.IsConnected() {
		topic := resolveBindingWriteSubscribeTopic(wt, a.appID, g.ID, g.Device.DeviceID)
		_ = waitMQTTToken(a.ctx, c.Unsubscribe(topic))
	}
	zap.L().Info("generic-mqtt: deregistered binding from northbound app", zap.String("groupId", g.ID), zap.String("appId", a.appID))
}

// RegisterGroup 实现 northRegister 接口，支持被多个 Group 关联共享。
func (a *app) RegisterGroup(g *core.Group) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.groups[g.ID] = g
	zap.L().Info("generic-mqtt: registered group to northbound app", zap.String("groupId", g.ID), zap.String("appId", a.appID))
	return true
}

// DeregisterGroup 实现 northRegister 接口。
func (a *app) DeregisterGroup(g *core.Group) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.bindings, g.ID)
	delete(a.groups, g.ID)
	zap.L().Info("generic-mqtt: deregistered group from northbound app", zap.String("groupId", g.ID), zap.String("appId", a.appID))
}

// Close 优雅断开 MQTT 客户端。
func (a *app) Close() error {
	a.commandMu.Lock()
	a.closing = true
	if a.cancel != nil {
		a.cancel()
	}
	a.commandMu.Unlock()
	a.commandWG.Wait()
	a.lifecycleWG.Wait()
	a.mu.Lock()
	client := a.client
	a.client = nil
	a.mu.Unlock()

	if client != nil {
		client.Disconnect(1000)
	}
	return nil
}

// State 获取实时连通状态。
func (a *app) State() *core.NorthState {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.client == nil {
		return &core.NorthState{Connected: false, LastError: "client not initialized", Stats: a.stats()}
	}
	state := &core.NorthState{Connected: a.client.IsConnected(), Stats: a.stats()}
	if !state.Connected {
		state.LastError = "broker is not connected"
	}
	return state
}

func (a *app) stats() map[string]int64 {
	return map[string]int64{
		"published":      a.published.Load(),
		"publishFailed":  a.publishFailed.Load(),
		"dropped":        a.dropped.Load(),
		"commandDropped": a.commandDropped.Load(),
	}
}

func waitMQTTToken(ctx context.Context, token mqtt.Token) error {
	timer := time.NewTimer(mqttOperationTimeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("mqtt operation timeout")
	case <-token.Done():
		return token.Error()
	}
}
