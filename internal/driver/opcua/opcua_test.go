// Package opcua 测试 OPC UA 南向插件。
// @author jhzhang
// @date 2026-06-08
package opcua

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gopcua/opcua/ua"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func TestParseConfig(t *testing.T) {
	tests := []struct {
		name    string
		input   map[string]interface{}
		wantErr bool
		want    OPCUAConfig
	}{
		{
			name: "missing endpoint",
			input: map[string]interface{}{
				"policy": "None",
			},
			wantErr: true,
		},
		{
			name: "valid anonymous config with defaults",
			input: map[string]interface{}{
				"endpoint": "opc.tcp://127.0.0.1:4840",
			},
			wantErr: false,
			want: OPCUAConfig{
				Endpoint: "opc.tcp://127.0.0.1:4840",
				Policy:   "None",
				Mode:     "None",
				Auth:     "Anonymous",
				Timeout:  10 * time.Second,
			},
		},
		{
			name: "valid userauth config",
			input: map[string]interface{}{
				"endpoint": "opc.tcp://localhost:4840",
				"policy":   "Basic256Sha256",
				"mode":     "SignAndEncrypt",
				"auth":     "Username",
				"username": "admin",
				"password": "password123",
				"timeout":  "5s",
			},
			wantErr: false,
			want: OPCUAConfig{
				Endpoint: "opc.tcp://localhost:4840",
				Policy:   "Basic256Sha256",
				Mode:     "SignAndEncrypt",
				Auth:     "Username",
				Username: "admin",
				Password: "password123",
				Timeout:  5 * time.Second,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseConfig(tt.input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseConfig() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				if got.Endpoint != tt.want.Endpoint ||
					got.Policy != tt.want.Policy ||
					got.Mode != tt.want.Mode ||
					got.Auth != tt.want.Auth ||
					got.Username != tt.want.Username ||
					got.Password != tt.want.Password ||
					got.Timeout != tt.want.Timeout {
					t.Fatalf("parseConfig() = %+v, want %+v", got, tt.want)
				}
			}
		})
	}
}

func TestGetSecurityPolicy(t *testing.T) {
	tests := []struct {
		policy string
		want   string
	}{
		{"Basic256Sha256", "http://opcfoundation.org/UA/SecurityPolicy#Basic256Sha256"},
		{"Basic128Rsa15", "http://opcfoundation.org/UA/SecurityPolicy#Basic128Rsa15"},
		{"None", "http://opcfoundation.org/UA/SecurityPolicy#None"},
		{"Unknown", "http://opcfoundation.org/UA/SecurityPolicy#None"},
	}

	for _, tt := range tests {
		got := getSecurityPolicy(tt.policy)
		if got != tt.want {
			t.Errorf("getSecurityPolicy(%q) = %q, want %q", tt.policy, got, tt.want)
		}
	}
}

func TestGetMessageSecurityMode(t *testing.T) {
	tests := []struct {
		mode string
		want ua.MessageSecurityMode
	}{
		{"Sign", ua.MessageSecurityModeSign},
		{"SignAndEncrypt", ua.MessageSecurityModeSignAndEncrypt},
		{"None", ua.MessageSecurityModeNone},
		{"Unknown", ua.MessageSecurityModeNone},
	}

	for _, tt := range tests {
		got := getMessageSecurityMode(tt.mode)
		if got != tt.want {
			t.Errorf("getMessageSecurityMode(%q) = %v, want %v", tt.mode, got, tt.want)
		}
	}
}

func TestDescriptor(t *testing.T) {
	desc := Descriptor()
	if desc.Type != DriverName {
		t.Errorf("Descriptor().Type = %q, want %q", desc.Type, DriverName)
	}
	if len(desc.ConnectionSchema) == 0 {
		t.Error("expected non-empty ConnectionSchema")
	}
	if len(desc.TagSchema) == 0 {
		t.Error("expected non-empty TagSchema")
	}
}

func TestNewDriver(t *testing.T) {
	cfg := core.DriverConfig{
		Config: map[string]interface{}{
			"endpoint": "opc.tcp://localhost:4840",
		},
		ReadTimeout:    2 * time.Second,
		ReconnectDelay: 10 * time.Second,
	}
	driver, err := NewDriver(context.Background(), "test-opcua", cfg)
	if err != nil {
		t.Fatalf("NewDriver() failed: %v", err)
	}
	if driver.Name() != "test-opcua" {
		t.Errorf("driver.Name() = %q, want %q", driver.Name(), "test-opcua")
	}

	impl, ok := driver.(*driverImpl)
	if !ok {
		t.Fatal("expected driver to be *driverImpl")
	}
	if impl.cfg.Timeout != 2*time.Second {
		t.Errorf("impl.cfg.Timeout = %v, want %v", impl.cfg.Timeout, 2*time.Second)
	}
	if impl.reconnectDelay != 10*time.Second {
		t.Errorf("impl.reconnectDelay = %v, want %v", impl.reconnectDelay, 10*time.Second)
	}
}

func TestStatus(t *testing.T) {
	d := &driverImpl{
		stats:     map[string]int64{"ok.4": 10},
		lastError: "some error",
		lastTime:  time.Date(2026, 6, 7, 12, 0, 0, 0, time.UTC),
	}

	status := d.Status()
	if status.Connected {
		t.Error("expected Connected to be false because client is nil")
	}
	if status.LastError != "some error" {
		t.Errorf("status.LastError = %q, want %q", status.LastError, "some error")
	}
	if status.Stats["ok.4"] != 10 {
		t.Errorf("status.Stats[\"ok.4\"] = %d, want %d", status.Stats["ok.4"], 10)
	}
}

func TestReadTagsWhileOffline(t *testing.T) {
	cfg := core.DriverConfig{
		Config: map[string]interface{}{
			"endpoint": "opc.tcp://127.0.0.1:12345",
			"timeout":  "50ms",
		},
		ReconnectDelay: 1 * time.Second,
	}
	driver, err := NewDriver(context.Background(), "test-opcua-offline", cfg)
	if err != nil {
		t.Fatalf("failed to create driver: %v", err)
	}

	tags := []core.Tag{
		{ID: "tag-1", Name: "Temperature", Config: map[string]interface{}{"nodeId": "ns=2;s=Demo.Tag"}},
	}

	start := time.Now()
	values, err := driver.ReadTags(context.Background(), tags)
	if err != nil {
		t.Fatalf("ReadTags returned error: %v", err)
	}
	duration := time.Since(start)

	if len(values) != 1 {
		t.Fatalf("expected 1 result, got %d", len(values))
	}
	if values[0].Quality != core.QualityBad {
		t.Errorf("expected quality to be bad, got %s", values[0].Quality)
	}
	if values[0].Error == "" {
		t.Error("expected non-empty error message")
	}

	if duration > 500*time.Millisecond {
		t.Errorf("ReadTags took too long: %v, expected under 500ms", duration)
	}

	// 立即再次调用 ReadTags，由于重连冷却保护机制，在 cooldown 期应立即得到 delayed 错误
	values2, err := driver.ReadTags(context.Background(), tags)
	if err != nil {
		t.Fatalf("second ReadTags returned error: %v", err)
	}
	if values2[0].Error == "" || !strings.Contains(values2[0].Error, "opcua reconnect delayed") {
		t.Errorf("expected reconnect delayed error, got: %s", values2[0].Error)
	}
}

func TestBrowseReal(t *testing.T) {
	if os.Getenv("RUN_OPCUA_REAL_TEST") != "true" {
		t.Skip("Skipping OPC UA real server integration test; set RUN_OPCUA_REAL_TEST=true to run")
	}
	cfg := core.DriverConfig{
		Config: map[string]interface{}{
			"endpoint": "opc.tcp://172.15.11.225:53530/OPCUA/SimulationServer",
			"timeout":  "5s",
		},
	}
	driver, err := NewDriver(context.Background(), "test-opcua-real", cfg)
	if err != nil {
		t.Fatalf("failed to create driver: %v", err)
	}

	impl, ok := driver.(*driverImpl)
	if !ok {
		t.Fatal("expected driver to be *driverImpl")
	}

	ctx := context.Background()
	items, err := impl.Browse(ctx, "ns=5;s=StaticVariables")
	if err != nil {
		t.Fatalf("Browse failed: %v", err)
	}

	if len(items) == 0 {
		t.Fatal("expected non-empty items")
	}

	typeMap := map[string]string{}
	for _, item := range items {
		typeMap[item.ID] = item.Type
		t.Logf("item: %s, type: %s", item.ID, item.Type)
	}

	// 验证类型是否正确映射，且没有发生 EOF
	if typeMap["ns=5;s=Boolean"] != "bool" {
		t.Errorf("expected ns=5;s=Boolean type to be 'bool', got %q", typeMap["ns=5;s=Boolean"])
	}
	if typeMap["ns=5;s=Int16"] != "int16" {
		t.Errorf("expected ns=5;s=Int16 type to be 'int16', got %q", typeMap["ns=5;s=Int16"])
	}
	if typeMap["ns=5;s=Double"] != "float64" {
		t.Errorf("expected ns=5;s=Double type to be 'float64', got %q", typeMap["ns=5;s=Double"])
	}
}

func TestCoerceVariantValue(t *testing.T) {
	tests := []struct {
		name    string
		typ     core.DataType
		input   interface{}
		want    interface{}
		wantErr bool
	}{
		{"bool from string", core.TypeBool, "true", true, false},
		{"bool from float", core.TypeBool, float64(0), false, false},
		{"int16 from float", core.TypeInt16, float64(-42), int16(-42), false},
		{"int16 overflow", core.TypeInt16, float64(40000), nil, true},
		{"uint16 from float", core.TypeUInt16, float64(500), uint16(500), false},
		{"uint16 negative", core.TypeUInt16, float64(-1), nil, true},
		{"int32 from float", core.TypeInt32, float64(123456), int32(123456), false},
		{"uint32 from float", core.TypeUInt32, float64(3000000000), uint32(3000000000), false},
		{"int64 from string", core.TypeInt64, "9876543210", int64(9876543210), false},
		{"uint64 from float", core.TypeUInt64, float64(42), uint64(42), false},
		{"float32 from float64", core.TypeFloat32, float64(12.5), float32(12.5), false},
		{"float64 from string", core.TypeFloat64, "3.14159", float64(3.14159), false},
		{"string from int", core.TypeString, 123, "123", false},
		{"bytes from hex", core.TypeBytes, "0x0a 0b", []byte{0x0a, 0x0b}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := coerceVariantValue(tc.typ, tc.input)
			if (err != nil) != tc.wantErr {
				t.Fatalf("coerceVariantValue() error = %v, wantErr %v", err, tc.wantErr)
			}
			if !tc.wantErr && !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("coerceVariantValue() = %#v (%T), want %#v (%T)", got, got, tc.want, tc.want)
			}
		})
	}
}

func TestDataValueToTagValueHandlesNilValues(t *testing.T) {
	tag := core.Tag{ID: "t1", Name: "temp"}

	tvNil := dataValueToTagValue(tag, nil)
	if tvNil.Quality != core.QualityBad || !strings.Contains(tvNil.Error, "nil data") {
		t.Fatalf("expected bad quality for nil DataValue, got %+v", tvNil)
	}

	tvNilVariant := dataValueToTagValue(tag, &ua.DataValue{Status: ua.StatusOK, Value: nil})
	if tvNilVariant.Quality != core.QualityBad || !strings.Contains(tvNilVariant.Error, "nil variant") {
		t.Fatalf("expected bad quality for nil variant, got %+v", tvNilVariant)
	}

	tvBadStatus := dataValueToTagValue(tag, &ua.DataValue{Status: ua.StatusBadNodeIDUnknown})
	if tvBadStatus.Quality != core.QualityBad || !strings.Contains(tvBadStatus.Error, "status:") {
		t.Fatalf("expected bad quality for non-OK status, got %+v", tvBadStatus)
	}

	v, _ := ua.NewVariant(int32(77))
	tvOK := dataValueToTagValue(tag, &ua.DataValue{Status: ua.StatusOK, Value: v})
	if tvOK.Quality != core.QualityGood || tvOK.Value != int32(77) {
		t.Fatalf("expected good quality int32(77), got %+v", tvOK)
	}
}

func TestConnectSignAndEncryptRequiresCertAndKeyFiles(t *testing.T) {
	drv, err := NewDriver(context.Background(), "secure-opcua", core.DriverConfig{
		Config: map[string]interface{}{
			"endpoint": "opc.tcp://127.0.0.1:4840",
			"policy":   "Basic256Sha256",
			"mode":     "SignAndEncrypt",
		},
	})
	if err != nil {
		t.Fatalf("NewDriver failed: %v", err)
	}
	err = drv.Connect(context.Background())
	if err == nil || !strings.Contains(err.Error(), "certFile and keyFile are required") {
		t.Fatalf("expected certFile and keyFile requirement error, got %v", err)
	}

	if err := drv.WriteTag(context.Background(), core.Tag{ID: "ro", Access: core.AccessRO}, 1); !errors.Is(err, core.ErrTagReadOnly) {
		t.Fatalf("expected ErrTagReadOnly, got %v", err)
	}
	_ = drv.Disconnect()
}

func TestIsCallerContextErrorOnlyTreatsCancelAsCallerOwned(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if !isCallerContextError(canceled, context.Canceled) {
		t.Fatal("canceled caller context should keep the session")
	}
	timedOut, cancelTimed := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancelTimed()
	time.Sleep(time.Millisecond)
	if isCallerContextError(timedOut, context.DeadlineExceeded) {
		t.Fatal("read deadline must recycle the session")
	}
	if isCallerContextError(context.Background(), context.DeadlineExceeded) {
		t.Fatal("deadline error must recycle the session")
	}
}

func TestSubscribeSupervisorDialsOnlyWhenSubscriptionsExist(t *testing.T) {
	pollOnly, err := NewDriver(context.Background(), "poll-only", core.DriverConfig{
		Config:         map[string]interface{}{"endpoint": "opc.tcp://127.0.0.1:12345", "timeout": "50ms"},
		ReconnectDelay: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pollOnly.Disconnect() }()
	time.Sleep(120 * time.Millisecond)
	if pollOnly.Status().LastError != "" {
		t.Fatalf("poll-only supervisor dialed: %s", pollOnly.Status().LastError)
	}

	subscribed, err := NewDriver(context.Background(), "sub-only", core.DriverConfig{
		Config:         map[string]interface{}{"endpoint": "opc.tcp://127.0.0.1:12345", "timeout": "50ms"},
		ReconnectDelay: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = subscribed.Disconnect() }()
	impl := subscribed.(*driverImpl)
	_ = impl.SyncGroup(context.Background(), &core.Group{ID: "g1", Mode: core.GroupModeSubscribe}, []*core.Tag{
		{ID: "t1", Name: "temp", Config: map[string]interface{}{"nodeId": "i=2258"}},
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if subscribed.Status().LastError != "" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("subscribe-only driver did not try to reconnect")
}

func TestValidateTagWriteTagsAndDataPushMapping(t *testing.T) {
	drv, err := NewDriver(context.Background(), "opc-phase2", core.DriverConfig{
		Config: map[string]interface{}{"endpoint": "opc.tcp://127.0.0.1:4840"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = drv.Disconnect() }()

	v := drv.(core.TagValidator)
	if err := v.ValidateTag(core.Tag{ID: "ok1", Address: "ns=2;s=Demo.Temp", Type: core.TypeFloat32}); err != nil {
		t.Fatalf("expected valid address nodeId, got %v", err)
	}
	if err := v.ValidateTag(core.Tag{ID: "ok2", Type: core.TypeInt32, Config: map[string]interface{}{"nodeId": "i=85"}}); err != nil {
		t.Fatalf("expected valid config.nodeId, got %v", err)
	}
	if err := v.ValidateTag(core.Tag{ID: "bad1", Address: ""}); err == nil {
		t.Fatal("expected empty nodeId error")
	}
	if err := v.ValidateTag(core.Tag{ID: "bad1b", Address: "ns=bad;i=abc"}); err == nil {
		t.Fatal("expected invalid nodeId syntax error")
	}
	if err := v.ValidateTag(core.Tag{ID: "bad2", Address: "i=85", Type: core.DataType("matrix")}); err == nil {
		t.Fatal("expected unsupported type error")
	}

	// WriteTags validates per-item before attempting network connect
	bw := drv.(core.BatchTagWriter)
	results := bw.WriteTags(context.Background(), []core.TagWrite{
		{Tag: core.Tag{ID: "w1", Name: "ro", Address: "i=1", Access: core.AccessRO}, Value: 1},
		{Tag: core.Tag{ID: "w2", Name: "badNode", Address: "ns=bad;i=abc", Access: core.AccessRW, Type: core.TypeInt16}, Value: 1},
		{Tag: core.Tag{ID: "w3", Name: "overflow", Address: "i=2", Access: core.AccessRW, Type: core.TypeInt16}, Value: 70000},
	})
	if len(results) != 3 || results[0].Error == nil || results[1].Error == nil || results[2].Error == nil {
		t.Fatalf("expected all invalid writes to fail individually, got %+v", results)
	}

	// SyncGroup + DataPusher notification mapping
	var pushedGroup string
	var pushedVals []core.TagValue
	drv.(core.DataPusher).SetPushHandler(func(gid string, vals []core.TagValue) {
		pushedGroup = gid
		pushedVals = vals
	})
	gs := drv.(core.GroupSyncer)
	t1 := &core.Tag{ID: "t1", Name: "pressure", Address: "ns=2;s=Pressure", Type: core.TypeFloat64}
	if err := gs.SyncGroup(context.Background(), &core.Group{ID: "g-sub", Mode: core.GroupModeSubscribe, IntervalMs: 250}, []*core.Tag{t1}); err != nil {
		t.Fatalf("SyncGroup failed: %v", err)
	}
	valVar, _ := ua.NewVariant(float64(9.81))
	dcn := &ua.DataChangeNotification{
		MonitoredItems: []*ua.MonitoredItemNotification{
			{
				ClientHandle: 1,
				Value:        &ua.DataValue{Status: ua.StatusOK, Value: valVar},
			},
		},
	}
	mapped := notificationsToTagValues(dcn, map[uint32]core.Tag{1: *t1})
	if len(mapped) != 1 || mapped[0].Quality != core.QualityGood || mapped[0].Value != float64(9.81) {
		t.Fatalf("unexpected mapped values: %+v", mapped)
	}
	drv.(*driverImpl).emitPush("g-sub", mapped)
	if pushedGroup != "g-sub" || len(pushedVals) != 1 || pushedVals[0].Value != float64(9.81) {
		t.Fatalf("unexpected push callback output: group=%s vals=%+v", pushedGroup, pushedVals)
	}
	if err := gs.RemoveGroup(context.Background(), "g-sub"); err != nil {
		t.Fatalf("RemoveGroup failed: %v", err)
	}
}
