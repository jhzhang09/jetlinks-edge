package externalplugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func TestBuiltExternalPluginsE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess plugin build test in -short mode")
	}

	pluginDir := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}

	buildAndManifest := func(pkg, binName, manifestName string) {
		t.Helper()
		binPath := filepath.Join(pluginDir, binName+ext)
		buildCmd := exec.Command("go", "build", "-o", binPath, pkg)
		if out, err := buildCmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s failed: %v\n%s", pkg, err, out)
		}
		manifestCmd := exec.Command(binPath, "--print-manifest")
		manifestBytes, err := manifestCmd.Output()
		if err != nil {
			t.Fatalf("print manifest for %s failed: %v", binName, err)
		}
		if err := os.WriteFile(filepath.Join(pluginDir, manifestName), manifestBytes, 0644); err != nil {
			t.Fatalf("write manifest %s: %v", manifestName, err)
		}
	}

	buildAndManifest("github.com/jhzhang09/jetlinks-edge/cmd/plugins/south-simulator", "south-simulator", "south-simulator.json")
	buildAndManifest("github.com/jhzhang09/jetlinks-edge/cmd/plugins/south-http", "south-http", "south-http.json")
	buildAndManifest("github.com/jhzhang09/jetlinks-edge/cmd/plugins/north-webhook", "north-webhook", "north-webhook.json")
	buildAndManifest("github.com/jhzhang09/jetlinks-edge/cmd/plugins/north-influxdb", "north-influxdb", "north-influxdb.json")

	drivers := core.NewDriverRegistry()
	north := core.NewNorthRegistry()
	mgr := NewManager(pluginDir, drivers, north)
	defer mgr.Close()

	cs, err := mgr.Reload()
	if err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	if errs := mgr.Errors(); len(errs) > 0 {
		t.Fatalf("unexpected plugin load errors: %+v", errs)
	}
	if len(cs.DriverTypes) != 2 {
		t.Fatalf("expected 2 driver plugins loaded, got %+v", cs)
	}
	if len(cs.NorthTypes) != 2 {
		t.Fatalf("expected 2 north plugins loaded, got %+v", cs)
	}

	// ---- Exercise south-simulator via v2 driver adapter ----
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	drv, err := drivers.CreateLifecycle(ctx, "simulator", core.DriverConfig{
		GroupID: "sim-conn",
		Config:  map[string]interface{}{"seed": 11, "faultRate": 0, "pushIntervalMs": 120},
	})
	if err != nil {
		t.Fatalf("CreateLifecycle simulator: %v", err)
	}
	defer func() { _ = drv.Disconnect() }()

	if err := drv.Connect(ctx); err != nil {
		t.Fatalf("simulator Connect: %v", err)
	}
	if st := drv.Status(); !st.Connected {
		t.Fatalf("expected simulator connected, got %+v", st)
	}

	browser := drv.(core.NodeBrowser)
	nodes, err := browser.Browse(ctx, "")
	if err != nil || len(nodes) != 2 {
		t.Fatalf("Browse root failed: %+v, err=%v", nodes, err)
	}
	children, err := browser.Browse(ctx, "actuators")
	if err != nil || len(children) == 0 {
		t.Fatalf("Browse actuators failed: %+v, err=%v", children, err)
	}

	validator := drv.(core.TagValidator)
	if err := validator.ValidateTag(core.Tag{Name: "bad", Config: map[string]interface{}{"waveform": "invalid"}}); err == nil {
		t.Fatal("expected ValidateTag to reject invalid waveform")
	}

	tag := core.Tag{
		ID:     "t-setpoint",
		Name:   "setpoint",
		Type:   core.TypeFloat64,
		Access: core.AccessRW,
		Config: map[string]interface{}{"waveform": "constant", "initial": 50},
	}
	reader := drv.(core.TagReader)
	vals, err := reader.ReadTags(ctx, []core.Tag{tag})
	if err != nil || len(vals) != 1 || vals[0].Value != float64(50) {
		t.Fatalf("ReadTags failed: %+v, err=%v", vals, err)
	}

	writer := drv.(core.TagWriter)
	if err := writer.WriteTag(ctx, tag, 88.5); err != nil {
		t.Fatalf("WriteTag failed: %v", err)
	}
	vals, err = reader.ReadTags(ctx, []core.Tag{tag})
	if err != nil || vals[0].Value != 88.5 {
		t.Fatalf("ReadTags after write failed: %+v, err=%v", vals, err)
	}

	pusher := drv.(core.DataPusher)
	pushedCh := make(chan []core.TagValue, 1)
	pusher.SetPushHandler(func(groupID string, values []core.TagValue) {
		if groupID == "g-sim" && len(values) > 0 {
			select {
			case pushedCh <- values:
			default:
			}
		}
	})
	syncer := drv.(core.GroupSyncer)
	if err := syncer.SyncGroup(ctx, &core.Group{ID: "g-sim", Mode: core.GroupModeSubscribe, IntervalMs: 120}, []*core.Tag{&tag}); err != nil {
		t.Fatalf("SyncGroup subscribe failed: %v", err)
	}
	select {
	case pushed := <-pushedCh:
		if pushed[0].Value != 88.5 {
			t.Fatalf("expected pushed override 88.5, got %v", pushed[0].Value)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for simulator pushValues host call")
	}
	_ = syncer.RemoveGroup(ctx, "g-sim")

	// ---- Exercise north-webhook via v2 north adapter ----
	var (
		mu      sync.Mutex
		gotBody map[string]interface{}
		gotSig  string
	)
	webhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		gotBody = body
		gotSig = r.Header.Get("X-JetLinks-Signature")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer webhookSrv.Close()

	nh, err := north.CreateMessageHandler(ctx, "http-webhook", core.NorthAppConfig{
		AppID: "wh-1",
		Config: map[string]interface{}{
			"url":    webhookSrv.URL,
			"secret": "e2e-secret",
		},
	})
	if err != nil {
		t.Fatalf("CreateMessageHandler http-webhook: %v", err)
	}
	if lc, ok := nh.(core.NorthLifecycle); ok {
		defer func() { _ = lc.Close() }()
	}

	if err := nh.OnMessage(ctx, core.NorthMessage{
		GroupID:   "g-sim",
		ProductID: "sim-prod",
		DeviceID:  "sim-dev-1",
		Type:      "property-report",
		Timestamp: time.Now(),
		Payload:   map[string]interface{}{"properties": map[string]interface{}{"setpoint": 88.5}},
		BindingConfig: map[string]interface{}{
			"eventName": "sim-telemetry",
		},
	}); err != nil {
		t.Fatalf("webhook OnMessage failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotSig == "" || gotBody["event"] != "sim-telemetry" || gotBody["deviceId"] != "sim-dev-1" {
		t.Fatalf("unexpected webhook delivery: sig=%q body=%+v", gotSig, gotBody)
	}

	// ---- Exercise south-http via v2 driver adapter ----
	httpSourceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"temp":31.4}}`))
	}))
	defer httpSourceSrv.Close()

	httpDrv, err := drivers.CreateLifecycle(ctx, "http-poller", core.DriverConfig{
		GroupID: "http-conn",
		Config: map[string]interface{}{
			"baseUrl":     httpSourceSrv.URL,
			"defaultPath": "/status",
		},
	})
	if err != nil {
		t.Fatalf("CreateLifecycle http-poller: %v", err)
	}
	defer func() { _ = httpDrv.Disconnect() }()
	if err := httpDrv.Connect(ctx); err != nil {
		t.Fatalf("http-poller Connect: %v", err)
	}
	httpVals, err := httpDrv.(core.TagReader).ReadTags(ctx, []core.Tag{
		{ID: "ht-1", Name: "temp", Type: core.TypeFloat64, Access: core.AccessRO, Config: map[string]interface{}{"jsonPath": "data.temp"}},
	})
	if err != nil || len(httpVals) != 1 || httpVals[0].Quality != core.QualityGood || httpVals[0].Value != 31.4 {
		t.Fatalf("http-poller ReadTags failed: %+v, err=%v", httpVals, err)
	}

	// ---- Exercise north-influxdb via v2 north adapter ----
	var (
		influxMu   sync.Mutex
		influxLine string
	)
	influxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf [4096]byte
		n, _ := r.Body.Read(buf[:])
		influxMu.Lock()
		influxLine = string(buf[:n])
		influxMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer influxSrv.Close()

	influxNorth, err := north.CreateMessageHandler(ctx, "influxdb-line", core.NorthAppConfig{
		AppID: "inf-1",
		Config: map[string]interface{}{
			"writeUrl":    influxSrv.URL + "/api/v2/write",
			"measurement": "plant_e2e",
			"precision":   "ms",
		},
	})
	if err != nil {
		t.Fatalf("CreateMessageHandler influxdb-line: %v", err)
	}
	if lc, ok := influxNorth.(core.NorthLifecycle); ok {
		defer func() { _ = lc.Close() }()
	}
	if err := influxNorth.OnMessage(ctx, core.NorthMessage{
		GroupID:   "g-http",
		ProductID: "p-e2e",
		DeviceID:  "d-e2e",
		Type:      "property-report",
		Timestamp: time.UnixMilli(1700000000000),
		Payload:   map[string]interface{}{"properties": map[string]interface{}{"temp": 31.4}},
	}); err != nil {
		t.Fatalf("influxdb-line OnMessage failed: %v", err)
	}
	influxMu.Lock()
	defer influxMu.Unlock()
	if influxLine == "" || influxLine != "plant_e2e,device_id=d-e2e,group_id=g-http,product_id=p-e2e temp=31.4 1700000000000" {
		t.Fatalf("unexpected influxdb line: %q", influxLine)
	}
}
