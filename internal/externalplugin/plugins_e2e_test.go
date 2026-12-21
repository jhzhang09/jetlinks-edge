package externalplugin

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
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
	buildAndManifest("github.com/jhzhang09/jetlinks-edge/cmd/plugins/south-s7", "south-s7", "south-s7.json")
	buildAndManifest("github.com/jhzhang09/jetlinks-edge/cmd/plugins/south-mqtt", "south-mqtt", "south-mqtt.json")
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
	if len(cs.DriverTypes) != 4 {
		t.Fatalf("expected 4 driver plugins loaded, got %+v", cs)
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

	// ---- Exercise south-s7 via v2 driver adapter ----
	s7Host, s7Port := startE2EMockS7Server(t)
	s7Drv, err := drivers.CreateLifecycle(ctx, "siemens-s7", core.DriverConfig{
		GroupID: "s7-conn",
		Config: map[string]interface{}{
			"host":      s7Host,
			"port":      s7Port,
			"rack":      0,
			"slot":      1,
			"timeoutMs": 3000,
		},
	})
	if err != nil {
		t.Fatalf("CreateLifecycle siemens-s7: %v", err)
	}
	defer func() { _ = s7Drv.Disconnect() }()
	if err := s7Drv.Connect(ctx); err != nil {
		t.Fatalf("siemens-s7 Connect: %v", err)
	}
	s7Tag := core.Tag{
		ID:      "s7-t1",
		Name:    "speed",
		Address: "DB1.DBW0",
		Type:    core.TypeInt16,
		Access:  core.AccessRW,
	}
	if err := s7Drv.(core.TagWriter).WriteTag(ctx, s7Tag, 1234); err != nil {
		t.Fatalf("siemens-s7 WriteTag: %v", err)
	}
	s7Vals, err := s7Drv.(core.TagReader).ReadTags(ctx, []core.Tag{s7Tag})
	if err != nil || len(s7Vals) != 1 || s7Vals[0].Quality != core.QualityGood {
		t.Fatalf("siemens-s7 ReadTags failed: %+v, err=%v", s7Vals, err)
	}
	if got, ok := s7Vals[0].Value.(float64); !ok || got != 1234 {
		t.Fatalf("siemens-s7 ReadTags expected 1234, got %T(%v)", s7Vals[0].Value, s7Vals[0].Value)
	}

	// ---- Exercise south-mqtt instantiation & ValidateTag (no external broker) ----
	mqttDrv, err := drivers.CreateLifecycle(ctx, "mqtt-sub", core.DriverConfig{
		GroupID: "mqtt-conn",
		Config: map[string]interface{}{
			"broker": "tcp://127.0.0.1:1883",
		},
	})
	if err != nil {
		t.Fatalf("CreateLifecycle mqtt-sub: %v", err)
	}
	defer func() { _ = mqttDrv.Disconnect() }()
	mqttValidator := mqttDrv.(core.TagValidator)
	if err := mqttValidator.ValidateTag(core.Tag{
		Name:   "temp",
		Type:   core.TypeFloat64,
		Access: core.AccessRO,
		Config: map[string]interface{}{
			"topic":    "factory/line1/+/telemetry",
			"jsonPath": "data.temp",
		},
	}); err != nil {
		t.Fatalf("mqtt-sub ValidateTag valid tag failed: %v", err)
	}
	if err := mqttValidator.ValidateTag(core.Tag{
		Name:   "bad",
		Type:   core.TypeFloat64,
		Access: core.AccessRO,
		Config: map[string]interface{}{},
	}); err == nil {
		t.Fatal("mqtt-sub ValidateTag expected error for missing topic")
	}
}

func startE2EMockS7Server(t *testing.T) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var (
		mu  sync.Mutex
		db1 = make([]byte, 64)
	)
	readTPKT := func(r io.Reader) ([]byte, error) {
		var hdr [4]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return nil, err
		}
		total := int(binary.BigEndian.Uint16(hdr[2:4]))
		if total < 4 {
			return nil, io.ErrUnexpectedEOF
		}
		payload := make([]byte, total-4)
		if _, err := io.ReadFull(r, payload); err != nil {
			return nil, err
		}
		return payload, nil
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				if _, err := readTPKT(c); err != nil {
					return
				}
				cc := []byte{
					0x03, 0x00, 0x00, 0x16,
					0x11, 0xD0, 0x00, 0x01, 0x00, 0x01, 0x00,
					0xC0, 0x01, 0x0A,
					0xC1, 0x02, 0x01, 0x00,
					0xC2, 0x02, 0x01, 0x01,
				}
				if _, err := c.Write(cc); err != nil {
					return
				}
				for {
					cotp, err := readTPKT(c)
					if err != nil || len(cotp) < 13 {
						return
					}
					s7 := cotp[int(cotp[0])+1:]
					pduRef := binary.BigEndian.Uint16(s7[4:6])
					paramLen := int(binary.BigEndian.Uint16(s7[6:8]))
					dataLen := int(binary.BigEndian.Uint16(s7[8:10]))
					params := s7[10 : 10+paramLen]
					data := s7[10+paramLen : 10+paramLen+dataLen]

					var respParams, respData []byte
					switch params[0] {
					case 0xF0: // Setup Communication
						respParams = []byte{0xF0, 0x00, 0x00, 0x01, 0x00, 0x01, 0x01, 0xE0} // 480
					case 0x04: // ReadVar (single DB1 item)
						spec := params[2:14]
						length := int(binary.BigEndian.Uint16(spec[4:6]))
						bitOff := int(spec[9])<<16 | int(spec[10])<<8 | int(spec[11])
						byteOff := bitOff / 8
						respParams = []byte{0x04, 0x01}
						mu.Lock()
						if byteOff+length <= len(db1) {
							bitLen := uint16(length * 8)
							respData = append(respData, 0xFF, 0x04, byte(bitLen>>8), byte(bitLen))
							respData = append(respData, db1[byteOff:byteOff+length]...)
						} else {
							respData = append(respData, 0x05, 0x00, 0x00, 0x00)
						}
						mu.Unlock()
					case 0x05: // WriteVar (single DB1 item)
						spec := params[2:14]
						length := int(binary.BigEndian.Uint16(spec[4:6]))
						bitOff := int(spec[9])<<16 | int(spec[10])<<8 | int(spec[11])
						byteOff := bitOff / 8
						payload := data[4 : 4+length]
						respParams = []byte{0x05, 0x01}
						mu.Lock()
						if byteOff+length <= len(db1) {
							copy(db1[byteOff:byteOff+length], payload)
							respData = []byte{0xFF}
						} else {
							respData = []byte{0x05}
						}
						mu.Unlock()
					}

					total := 4 + 3 + 12 + len(respParams) + len(respData)
					pkt := make([]byte, total)
					pkt[0] = 0x03
					binary.BigEndian.PutUint16(pkt[2:4], uint16(total))
					pkt[4] = 0x02
					pkt[5] = 0xF0
					pkt[6] = 0x80
					pkt[7] = 0x32
					pkt[8] = 0x03
					binary.BigEndian.PutUint16(pkt[11:13], pduRef)
					binary.BigEndian.PutUint16(pkt[13:15], uint16(len(respParams)))
					binary.BigEndian.PutUint16(pkt[15:17], uint16(len(respData)))
					copy(pkt[19:], respParams)
					copy(pkt[19+len(respParams):], respData)
					if _, err := c.Write(pkt); err != nil {
						return
					}
				}
			}(conn)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return host, port
}
