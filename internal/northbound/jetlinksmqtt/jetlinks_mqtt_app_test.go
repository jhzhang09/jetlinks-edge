package jetlinksmqtt

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func TestHandleCommandUsesInjectedExecutor(t *testing.T) {
	var received core.NorthCommand
	a := &app{
		cfg: AppConfig{ProductID: "gateway-product", DeviceID: "gateway-device"},
		commandExecutor: func(_ context.Context, cmd core.NorthCommand) (core.NorthCommandReply, error) {
			received = cmd
			return core.NorthCommandReply{ID: cmd.ID, Code: 0}, nil
		},
	}
	cmd := core.NorthCommand{ID: "message-1", GroupID: "group-1", Type: "read-property"}

	a.handleCommand(context.Background(), cmd)

	if received.ID != cmd.ID || received.GroupID != cmd.GroupID {
		t.Fatalf("executor received %+v, want %+v", received, cmd)
	}
}

func TestDecodeCommandSupportsOfficialReadAndWritePayloads(t *testing.T) {
	read, err := decodeCommand("child-1", "properties/read", []byte(`{"messageId":"r1","properties":["temperature"]}`))
	if err != nil {
		t.Fatal(err)
	}
	properties, ok := read.Payload["properties"].([]string)
	if !ok || len(properties) != 1 || properties[0] != "temperature" {
		t.Fatalf("unexpected read properties: %#v", read.Payload["properties"])
	}

	write, err := decodeCommand("child-1", "properties/write", []byte(`{"messageId":"w1","properties":{"setpoint":55}}`))
	if err != nil {
		t.Fatal(err)
	}
	values, ok := write.Payload["properties"].(map[string]interface{})
	if !ok || values["setpoint"] != float64(55) {
		t.Fatalf("unexpected write properties: %#v", write.Payload["properties"])
	}
}

func TestBuildReplyBodyDoesNotNestFunctionOutput(t *testing.T) {
	body := buildReplyBody(core.NorthCommand{Type: "invoke-function"}, core.NorthCommandReply{
		ID: "invoke-1", Code: 0, Payload: map[string]interface{}{"output": "done"},
	})
	if body["output"] != "done" {
		t.Fatalf("function output = %#v, want done", body["output"])
	}
}

func TestParseAppConfigKeepsNumericAndBooleanOptions(t *testing.T) {
	cfg, err := parseAppConfig(map[string]interface{}{
		"broker":         "tcp://127.0.0.1:1883",
		"productId":      "gateway-product",
		"deviceId":       "gateway-device",
		"username":       "token",
		"password":       "secret",
		"cleanSession":   false,
		"keepAlive":      float64(60),
		"timestampDelta": float64(240),
		"qos":            float64(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CleanSession || cfg.KeepAlive != 60 || cfg.TimestampDelta != 240 || cfg.QoS != 1 {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}
	if _, err := parseAppConfig(map[string]interface{}{
		"broker": "tcp://127.0.0.1:1883", "productId": "p", "deviceId": "d",
		"username": "u", "password": "p", "qos": 2,
	}); err == nil {
		t.Fatal("expected invalid qos to be rejected")
	}
}

func TestOnMessageReportsOfflineDrop(t *testing.T) {
	a := &app{cfg: AppConfig{ProductID: "gateway-product", DeviceID: "gateway-device"}}
	err := a.OnMessage(context.Background(), core.NorthMessage{
		DeviceID: "child-1", Timestamp: time.Now(), Payload: map[string]interface{}{},
	})
	if err == nil || a.stats()["dropped"] != 1 {
		t.Fatalf("expected observable offline drop, err=%v stats=%v", err, a.stats())
	}
}

func TestBoundDevicesSnapshotIncludesSouthDeviceStatus(t *testing.T) {
	a := &app{
		groups: map[string]*core.Group{
			deviceKey("product-1", "device-1"): {
				ID:      "group-1",
				Name:    "OPC UA",
				Driver:  "opc-ua",
				Enabled: true,
				Device:  core.DeviceConfig{ProductID: "product-1", DeviceID: "device-1"},
				Tags:    []core.Tag{{ID: "tag-1"}},
			},
		},
		statusProvider: func(groupID string) (core.DriverStatus, bool) {
			if groupID != "group-1" {
				return core.DriverStatus{}, false
			}
			return core.DriverStatus{Connected: true}, true
		},
	}

	boundDevices, info := a.boundDevicesSnapshot()
	if len(boundDevices) != 1 || boundDevices[0] != "device-1" {
		t.Fatalf("boundDevices = %#v, want [device-1]", boundDevices)
	}
	if len(info) != 1 || info[0].Status != southDeviceStatusOnline {
		t.Fatalf("boundDevicesInfo = %+v, want status %q", info, southDeviceStatusOnline)
	}

	payload, err := json.Marshal(info[0])
	if err != nil {
		t.Fatal(err)
	}
	var encoded map[string]interface{}
	if err := json.Unmarshal(payload, &encoded); err != nil {
		t.Fatal(err)
	}
	if encoded["status"] != southDeviceStatusOnline {
		t.Fatalf("encoded status = %#v, want %q", encoded["status"], southDeviceStatusOnline)
	}
}

type doneToken struct {
	mqtt.Token
	ch chan struct{}
}

func newDoneToken() *doneToken {
	ch := make(chan struct{})
	close(ch)
	return &doneToken{ch: ch}
}

func (t *doneToken) Done() <-chan struct{} { return t.ch }
func (t *doneToken) Error() error          { return nil }

type fakeMQTTClient struct {
	mqtt.Client
	mu          sync.Mutex
	connected   bool
	subscribed  []string
	unsubcribed []string
	published   []string
}

func (f *fakeMQTTClient) IsConnected() bool { return f.connected }

func (f *fakeMQTTClient) Subscribe(topic string, _ byte, _ mqtt.MessageHandler) mqtt.Token {
	f.mu.Lock()
	f.subscribed = append(f.subscribed, topic)
	f.mu.Unlock()
	return newDoneToken()
}

func (f *fakeMQTTClient) Unsubscribe(topics ...string) mqtt.Token {
	f.mu.Lock()
	f.unsubcribed = append(f.unsubcribed, topics...)
	f.mu.Unlock()
	return newDoneToken()
}

func (f *fakeMQTTClient) Publish(topic string, _ byte, _ bool, _ interface{}) mqtt.Token {
	f.mu.Lock()
	f.published = append(f.published, topic)
	f.mu.Unlock()
	return newDoneToken()
}

func TestDynamicCredentialsProviderAndGroupLifecycle(t *testing.T) {
	a := &app{
		appID: "gw-app",
		cfg: AppConfig{
			Broker:    "tcp://127.0.0.1:1883",
			ProductID: "gw-prod",
			DeviceID:  "gw-dev",
			SecureID:  "sec-id",
			SecureKey: "sec-key",
			KeepAlive: 30,
		},
		ctx:        context.Background(),
		groups:     map[string]*core.Group{},
		groupsByID: map[string]*core.Group{},
		deviceSubs: map[string]int{},
	}

	opts := a.buildOptions()
	if opts.CredentialsProvider == nil {
		t.Fatal("expected dynamic CredentialsProvider to be configured")
	}
	u, p := opts.CredentialsProvider()
	if !strings.HasPrefix(u, "sec-id|") || len(p) != 32 {
		t.Fatalf("unexpected dynamic credentials: user=%q passLen=%d", u, len(p))
	}

	fc := &fakeMQTTClient{connected: true}
	a.client = fc

	g1 := &core.Group{ID: "g1", Name: "G1", Device: core.DeviceConfig{ProductID: "cp1", DeviceID: "cd1"}}
	g2 := &core.Group{ID: "g2", Name: "G2", Device: core.DeviceConfig{ProductID: "cp1", DeviceID: "cd1"}}

	if !a.RegisterGroup(g1) {
		t.Fatal("RegisterGroup g1 failed")
	}
	if len(fc.subscribed) != 3 {
		t.Fatalf("expected 3 child topic subscriptions on 0->1, got %v", fc.subscribed)
	}
	if len(fc.published) != 2 ||
		!strings.HasSuffix(fc.published[0], "/child/cd1/register") ||
		!strings.HasSuffix(fc.published[1], "/child/cd1/online") {
		t.Fatalf("expected register & online publishes on 0->1, got %v", fc.published)
	}

	// Second group sharing same child device must NOT re-register or re-subscribe
	if !a.RegisterGroup(g2) {
		t.Fatal("RegisterGroup g2 failed")
	}
	if len(fc.subscribed) != 3 || len(fc.published) != 2 {
		t.Fatalf("unexpected duplicate subscribe/publish on 1->2: sub=%v pub=%v", fc.subscribed, fc.published)
	}

	// Deregister g1 (2->1): must NOT offline or unsubscribe
	a.DeregisterGroup(g1)
	if len(fc.unsubcribed) != 0 || len(fc.published) != 2 {
		t.Fatalf("unexpected offline/unsubscribe while g2 still active: unsub=%v pub=%v", fc.unsubcribed, fc.published)
	}

	// Deregister g2 (1->0): MUST publish offline and unsubscribe 3 topics
	a.DeregisterGroup(g2)
	if len(fc.unsubcribed) != 3 {
		t.Fatalf("expected 3 unsubscribes on 1->0, got %v", fc.unsubcribed)
	}
	if len(fc.published) != 3 || !strings.HasSuffix(fc.published[2], "/child/cd1/offline") {
		t.Fatalf("expected offline publish on 1->0, got %v", fc.published)
	}
}

func TestDescriptorBindingSchemaAndBindingAwareNorth(t *testing.T) {
	desc := Descriptor()
	if len(desc.BindingSchema) < 2 {
		t.Fatalf("expected BindingSchema with productId and deviceId, got %+v", desc.BindingSchema)
	}

	a := &app{
		cfg:        AppConfig{ProductID: "gw-p", DeviceID: "gw-d"},
		ctx:        context.Background(),
		groups:     map[string]*core.Group{},
		deviceSubs: map[string]int{},
	}
	fc := &fakeMQTTClient{connected: true}
	a.client = fc

	g := &core.Group{ID: "g1", Name: "G1"}
	binding := core.GroupNorthAppBinding{
		GroupID:    "g1",
		NorthAppID: "jl-1",
		Config: map[string]interface{}{
			"productId": "bind-p1",
			"deviceId":  "bind-d1",
		},
	}
	if !a.RegisterBinding(g, binding) {
		t.Fatal("RegisterBinding returned false")
	}
	if len(fc.published) != 2 || !strings.HasSuffix(fc.published[0], "/child/bind-d1/register") {
		t.Fatalf("expected child register for bind-d1, got %v", fc.published)
	}
	if err := a.OnMessage(context.Background(), core.NorthMessage{
		GroupID:       "g1",
		Timestamp:     time.UnixMilli(1700000000000),
		BindingConfig: binding.Config,
		Payload:       map[string]interface{}{"properties": map[string]interface{}{"temp": 21.5}},
	}); err != nil {
		t.Fatalf("OnMessage failed: %v", err)
	}
	if !strings.HasSuffix(fc.published[len(fc.published)-1], "/child/bind-d1/properties/report") {
		t.Fatalf("expected properties report for bind-d1, got %v", fc.published)
	}
	a.DeregisterBinding(g, binding)
	if !strings.HasSuffix(fc.published[len(fc.published)-1], "/child/bind-d1/offline") {
		t.Fatalf("expected offline publish for bind-d1, got %v", fc.published)
	}
}

func TestOnMessageEventTopic(t *testing.T) {
	a := &app{
		cfg: AppConfig{ProductID: "gw-p", DeviceID: "gw-d"},
	}
	fc := &fakeMQTTClient{connected: true}
	a.client = fc

	err := a.OnMessage(context.Background(), core.NorthMessage{
		GroupID:   "g1",
		DeviceID:  "child-9",
		Type:      "event",
		Timestamp: time.UnixMilli(1700000000000),
		Payload: map[string]interface{}{
			"event": "overtemp",
			"data":  map[string]interface{}{"temp": 99.1},
		},
	})
	if err != nil {
		t.Fatalf("OnMessage event failed: %v", err)
	}
	if len(fc.published) != 1 || fc.published[0] != "/gw-p/gw-d/child/child-9/event/overtemp" {
		t.Fatalf("expected event topic, got %v", fc.published)
	}
}

func TestTLSOptionsOnlyEnabledForTLSSchemes(t *testing.T) {
	plainCfg, err := parseAppConfig(map[string]interface{}{
		"broker": "tcp://127.0.0.1:1883", "productId": "p", "deviceId": "d",
		"username": "u", "password": "pw",
	})
	if err != nil {
		t.Fatalf("plain config failed: %v", err)
	}
	plainApp := &app{cfg: plainCfg}
	if opts := plainApp.buildOptions(); opts.TLSConfig != nil {
		t.Fatalf("expected nil TLSConfig for tcp:// broker, got %+v", opts.TLSConfig)
	}

	tlsCfg, err := parseAppConfig(map[string]interface{}{
		"broker": "tls://127.0.0.1:8883", "productId": "p", "deviceId": "d",
		"username": "u", "password": "pw", "insecureSkipVerify": true,
	})
	if err != nil {
		t.Fatalf("tls config failed: %v", err)
	}
	tlsApp := &app{cfg: tlsCfg}
	opts := tlsApp.buildOptions()
	if opts.TLSConfig == nil || opts.TLSConfig.MinVersion != tls.VersionTLS12 || !opts.TLSConfig.InsecureSkipVerify {
		t.Fatalf("unexpected TLSConfig for tls:// broker: %+v", opts.TLSConfig)
	}

	if _, err := parseAppConfig(map[string]interface{}{
		"broker": "tls://127.0.0.1:8883", "productId": "p", "deviceId": "d",
		"username": "u", "password": "pw", "clientCert": "/tmp/only-cert.pem",
	}); err == nil {
		t.Fatal("expected lone clientCert without clientKey to fail parseAppConfig")
	}
}
