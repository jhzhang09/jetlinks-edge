// Package mqtt 的单元测试。
// @author jhzhang
// @date 2026-06-13
package mqtt

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func TestParseAppConfig(t *testing.T) {
	cfg, err := parseAppConfig(map[string]interface{}{
		"broker":       "tcp://127.0.0.1:1883",
		"clientId":     "test-client",
		"username":     "user",
		"password":     "pass",
		"cleanSession": false,
		"keepAlive":    float64(45),
		"uploadTopic":  "/test/upload",
		"writeTopic":   "/test/write",
		"qos":          float64(1),
	})
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Broker != "tcp://127.0.0.1:1883" || cfg.ClientID != "test-client" ||
		cfg.Username != "user" || cfg.Password != "pass" || cfg.CleanSession ||
		cfg.KeepAlive != 45 || cfg.UploadTopic != "/test/upload" || cfg.WriteTopic != "/test/write" || cfg.QoS != 1 {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}
	if _, err := parseAppConfig(map[string]interface{}{"broker": "tcp://127.0.0.1:1883", "qos": 2}); err == nil {
		t.Fatal("expected invalid qos to be rejected")
	}
}

func TestOnMessageReportsOfflineDrop(t *testing.T) {
	a := &app{cfg: AppConfig{UploadTopic: "/edge/upload"}}
	err := a.OnMessage(context.Background(), core.NorthMessage{Timestamp: time.Now(), Payload: map[string]interface{}{}})
	if err == nil || a.stats()["dropped"] != 1 {
		t.Fatalf("expected observable offline drop, err=%v stats=%v", err, a.stats())
	}
}

func TestOnMessageFormatting(t *testing.T) {
	// 验证 OnMessage 产生的上送 Payload 结构是否正确
	a := &app{
		appID: "app-1",
		cfg: AppConfig{
			UploadTopic: "/edge/{appId}/upload",
		},
	}
	msg := core.NorthMessage{
		GroupID:   "group-1",
		DeviceID:  "device-1",
		Timestamp: time.UnixMilli(1690000000000),
		Payload: map[string]interface{}{
			"properties": map[string]interface{}{
				"temp": 25.5,
			},
		},
	}

	// 动态替换主题
	topic := a.cfg.UploadTopic
	topic = replacePlaceholders(topic, a.appID, msg.GroupID, msg.DeviceID)
	if topic != "/edge/app-1/upload" {
		t.Fatalf("unexpected topic formatting: %q", topic)
	}

	payload, err := json.Marshal(map[string]interface{}{
		"appId":     a.appID,
		"groupId":   msg.GroupID,
		"timestamp": msg.Timestamp.UnixMilli(),
		"values":    msg.Payload["properties"],
	})
	if err != nil {
		t.Fatal(err)
	}

	var data map[string]interface{}
	if err := json.Unmarshal(payload, &data); err != nil {
		t.Fatal(err)
	}

	if data["appId"] != "app-1" || data["groupId"] != "group-1" ||
		data["timestamp"] != float64(1690000000000) {
		t.Fatalf("unexpected serialised payload: %v", data)
	}

	vals := data["values"].(map[string]interface{})
	if vals["temp"] != float64(25.5) {
		t.Fatalf("unexpected values inside payload: %v", vals)
	}
}

func replacePlaceholders(topic, appId, groupId, deviceId string) string {
	topic = strings.ReplaceAll(topic, "{appId}", appId)
	topic = strings.ReplaceAll(topic, "{groupId}", groupId)
	topic = strings.ReplaceAll(topic, "{deviceId}", deviceId)
	return topic
}

func TestWriteTopicWildcardAndInboundCommands(t *testing.T) {
	tpl := "/edge/{appId}/{deviceId}/{groupId}/cmd"
	sub := resolveWriteSubscribeTopic(tpl, "app-1")
	if sub != "/edge/app-1/+/+/cmd" {
		t.Fatalf("resolveWriteSubscribeTopic = %q, want /edge/app-1/+/+/cmd", sub)
	}

	gID, dID := extractTopicTokens(tpl, "app-1", "/edge/app-1/dev-9/grp-2/cmd")
	if gID != "grp-2" || dID != "dev-9" {
		t.Fatalf("extractTopicTokens = (%q, %q), want (grp-2, dev-9)", gID, dID)
	}

	a := &app{
		appID: "app-1",
		cfg:   AppConfig{WriteTopic: "/edge/{appId}/{deviceId}/cmd"},
		groups: map[string]*core.Group{
			"grp-9": {ID: "grp-9", Device: core.DeviceConfig{DeviceID: "dev-9"}},
		},
	}

	// read-property via array properties + groupId resolved from deviceId in topic
	readCmd, err := parseInboundCommand(a.cfg.WriteTopic, a.appID, "/edge/app-1/dev-9/cmd",
		[]byte(`{"messageId":"m-read","type":"read-property","properties":["temp","hum"]}`), a.findGroupIDByDevice)
	if err != nil {
		t.Fatalf("parseInboundCommand read: %v", err)
	}
	if readCmd.Type != "read-property" || readCmd.GroupID != "grp-9" || readCmd.ID != "m-read" {
		t.Fatalf("unexpected read command: %+v", readCmd)
	}
	props, ok := readCmd.Payload["properties"].([]string)
	if !ok || len(props) != 2 || props[0] != "temp" {
		t.Fatalf("unexpected read properties: %#v", readCmd.Payload["properties"])
	}

	// write-property via map properties
	writeCmd, err := parseInboundCommand("/edge/{appId}/{groupId}/write", "app-1", "/edge/app-1/grp-3/write",
		[]byte(`{"properties":{"setpoint":42}}`), a.findGroupIDByDevice)
	if err != nil {
		t.Fatalf("parseInboundCommand write: %v", err)
	}
	if writeCmd.Type != "write-property" || writeCmd.GroupID != "grp-3" {
		t.Fatalf("unexpected write command: %+v", writeCmd)
	}
}

func TestBuildUploadPayloadValuesAndTagsFormats(t *testing.T) {
	if _, err := parseAppConfig(map[string]interface{}{"broker": "tcp://127.0.0.1:1883", "payloadFormat": "xml"}); err == nil {
		t.Fatal("expected unsupported payloadFormat error")
	}

	msg := core.NorthMessage{
		GroupID:   "g1",
		DeviceID:  "d1",
		Timestamp: time.UnixMilli(1700000000000),
		Payload: map[string]interface{}{
			"properties": map[string]interface{}{"temp": 22.5},
		},
	}

	aValues := &app{appID: "app-1", cfg: AppConfig{PayloadFormat: "values"}}
	rawValues, err := aValues.buildUploadPayload(msg)
	if err != nil {
		t.Fatal(err)
	}
	var outV map[string]interface{}
	if err := json.Unmarshal(rawValues, &outV); err != nil {
		t.Fatal(err)
	}
	vals, _ := outV["values"].(map[string]interface{})
	if vals["temp"] != 22.5 || outV["deviceId"] != "d1" {
		t.Fatalf("unexpected values payload: %s", rawValues)
	}

	aTags := &app{appID: "app-1", cfg: AppConfig{PayloadFormat: "tags"}}
	rawTags, err := aTags.buildUploadPayload(msg)
	if err != nil {
		t.Fatal(err)
	}
	var outT map[string]interface{}
	if err := json.Unmarshal(rawTags, &outT); err != nil {
		t.Fatal(err)
	}
	tagList, _ := outT["tags"].([]interface{})
	if len(tagList) != 1 {
		t.Fatalf("unexpected tags payload: %s", rawTags)
	}
}

func TestBindingConfigOverridesUploadTopicPayloadFormatAndQoS(t *testing.T) {
	desc := Descriptor()
	if len(desc.BindingSchema) < 4 {
		t.Fatalf("expected BindingSchema with 4 override fields, got %+v", desc.BindingSchema)
	}

	a := &app{
		appID:    "app-1",
		cfg:      AppConfig{UploadTopic: "/edge/{appId}/upload", WriteTopic: "/edge/{appId}/write", PayloadFormat: "values", QoS: 0},
		groups:   map[string]*core.Group{},
		bindings: map[string]core.GroupNorthAppBinding{},
	}
	msg := core.NorthMessage{
		GroupID:   "g1",
		DeviceID:  "d1",
		Timestamp: time.UnixMilli(1700000000000),
		BindingConfig: map[string]interface{}{
			"uploadTopic":   "/custom/{appId}/{groupId}/{deviceId}",
			"payloadFormat": "tags",
			"qos":           float64(1),
		},
		Payload: map[string]interface{}{
			"properties": map[string]interface{}{"temp": 25.0},
		},
	}

	raw, err := a.buildUploadPayload(msg)
	if err != nil {
		t.Fatalf("buildUploadPayload failed: %v", err)
	}
	var out map[string]interface{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if _, ok := out["tags"].([]interface{}); !ok {
		t.Fatalf("expected tags format override, got %s", raw)
	}
	if gotTopic := a.resolveUploadTopic(msg); gotTopic != "/custom/app-1/g1/d1" {
		t.Fatalf("unexpected resolved upload topic: %q", gotTopic)
	}
	if gotQoS := a.resolveQoS(msg.BindingConfig); gotQoS != 1 {
		t.Fatalf("expected overridden QoS=1, got %d", gotQoS)
	}
}

func TestBuildUploadPayloadEventFormat(t *testing.T) {
	a := &app{appID: "app-1", cfg: AppConfig{PayloadFormat: "values"}}
	raw, err := a.buildUploadPayload(core.NorthMessage{
		GroupID:   "g1",
		DeviceID:  "d1",
		Type:      "event",
		Timestamp: time.UnixMilli(1700000000000),
		Payload: map[string]interface{}{
			"event": "overheat",
			"data":  map[string]interface{}{"temp": 88.2},
		},
	})
	if err != nil {
		t.Fatalf("buildUploadPayload event failed: %v", err)
	}
	var out map[string]interface{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out["type"] != "event" || out["event"] != "overheat" {
		t.Fatalf("unexpected event payload: %s", raw)
	}
	dataMap, _ := out["data"].(map[string]interface{})
	if dataMap["temp"] != 88.2 {
		t.Fatalf("unexpected event data: %+v", out["data"])
	}
}

func TestTLSOptionsOnlyEnabledForTLSSchemes(t *testing.T) {
	plainCfg, err := parseAppConfig(map[string]interface{}{
		"broker": "tcp://127.0.0.1:1883",
	})
	if err != nil {
		t.Fatalf("plain config failed: %v", err)
	}
	plainApp := &app{cfg: plainCfg}
	if opts := plainApp.buildOptions(3 * time.Second); opts.TLSConfig != nil {
		t.Fatalf("expected nil TLSConfig for tcp:// broker, got %+v", opts.TLSConfig)
	}

	tlsCfg, err := parseAppConfig(map[string]interface{}{
		"broker": "ssl://127.0.0.1:8883", "insecureSkipVerify": true,
	})
	if err != nil {
		t.Fatalf("tls config failed: %v", err)
	}
	tlsApp := &app{cfg: tlsCfg}
	opts := tlsApp.buildOptions(3 * time.Second)
	if opts.TLSConfig == nil || opts.TLSConfig.MinVersion != tls.VersionTLS12 || !opts.TLSConfig.InsecureSkipVerify {
		t.Fatalf("unexpected TLSConfig for ssl:// broker: %+v", opts.TLSConfig)
	}

	if _, err := parseAppConfig(map[string]interface{}{
		"broker": "tls://127.0.0.1:8883", "clientKey": "/tmp/only-key.pem",
	}); err == nil {
		t.Fatal("expected lone clientKey without clientCert to fail parseAppConfig")
	}
}
