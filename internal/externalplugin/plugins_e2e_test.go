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
	buildAndManifest("github.com/jhzhang09/jetlinks-edge/cmd/plugins/north-webhook", "north-webhook", "north-webhook.json")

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
	if len(cs.DriverTypes) != 1 || cs.DriverTypes[0] != "simulator" {
		t.Fatalf("expected simulator driver loaded, got %+v", cs)
	}
	if len(cs.NorthTypes) != 1 || cs.NorthTypes[0] != "http-webhook" {
		t.Fatalf("expected http-webhook north loaded, got %+v", cs)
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
}
