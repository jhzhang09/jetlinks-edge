package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

func setupConfigAndDiagnosticsStore(t *testing.T) (*store.Store, *core.Runner) {
	t.Helper()
	st, err := store.New(config.StorageConfig{
		Driver: "sqlite",
		DSN:    "file:" + t.Name() + "?mode=memory&cache=shared",
	})
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ctx := context.Background()
	conn := &core.Connection{
		ID:      "conn-1",
		Name:    "PLC 1",
		Driver:  "modbus-tcp",
		Enabled: true,
		Config:  map[string]interface{}{"host": "127.0.0.1", "password": "super-secret-value"},
	}
	if err := st.SaveConnection(ctx, conn); err != nil {
		t.Fatal(err)
	}
	app := &core.NorthApp{
		ID:      "app-1",
		Name:    "North 1",
		Type:    "generic-mqtt",
		Enabled: true,
		Config:  map[string]interface{}{"broker": "tcp://127.0.0.1:1883", "password": "north-secret-value"},
	}
	if err := st.SaveNorthApp(ctx, app); err != nil {
		t.Fatal(err)
	}
	grp := &core.Group{
		ID:           "grp-1",
		Name:         "Group 1",
		ConnectionID: "conn-1",
		Enabled:      true,
		IntervalMs:   1000,
		Device:       core.DeviceConfig{ProductID: "p1", DeviceID: "d1", SecureKey: "grp-secret-value"},
	}
	if err := st.SaveGroup(ctx, grp); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTag(ctx, &core.Tag{ID: "tag-1", GroupID: "grp-1", Name: "temp", Address: "40001", Type: core.TypeInt16, Access: core.AccessRO}); err != nil {
		t.Fatal(err)
	}
	runner := core.NewRunner(core.NewDriverRegistry(), core.NewNorthRegistry(), st)
	return st, runner
}

func TestConfigImportDryRunMergeAndReplace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st, runner := setupConfigAndDiagnosticsStore(t)
	h := NewConfigIOHandler(runner, st, nil)

	r := gin.New()
	r.POST("/api/v1/config/import", h.Import)

	payload := GatewayConfigBundle{
		Connections: []core.Connection{
			{ID: "conn-1", Name: "PLC 1 updated", Driver: "modbus-tcp"},
			{ID: "conn-2", Name: "PLC 2 new", Driver: "modbus-tcp"},
		},
		Groups: []core.Group{
			{ID: "grp-2", Name: "Group 2", ConnectionID: "conn-2"},
		},
	}
	body, _ := json.Marshal(payload)

	// Merge dry-run: conn-1 update, conn-2 add, nothing removed.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/config/import?mode=merge&dryRun=true", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("merge dry-run code=%d body=%s", w.Code, w.Body.String())
	}
	var mergeResp struct {
		DryRun bool                         `json:"dryRun"`
		Mode   string                       `json:"mode"`
		Diff   map[string]ConfigDiffSection `json:"diff"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &mergeResp); err != nil {
		t.Fatal(err)
	}
	if !mergeResp.DryRun || mergeResp.Mode != "merge" {
		t.Fatalf("unexpected merge resp: %+v", mergeResp)
	}
	if len(mergeResp.Diff["connections"].Add) != 1 || mergeResp.Diff["connections"].Add[0] != "conn-2" ||
		len(mergeResp.Diff["connections"].Update) != 1 || mergeResp.Diff["connections"].Update[0] != "conn-1" ||
		len(mergeResp.Diff["connections"].Remove) != 0 ||
		len(mergeResp.Diff["groups"].Remove) != 0 {
		t.Fatalf("unexpected merge diff: %+v", mergeResp.Diff)
	}

	// Replace dry-run: grp-1 and app-1 and tag-1 marked for removal.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/config/import?mode=replace&dryRun=true", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("replace dry-run code=%d body=%s", w.Code, w.Body.String())
	}
	var replaceResp struct {
		Diff map[string]ConfigDiffSection `json:"diff"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &replaceResp); err != nil {
		t.Fatal(err)
	}
	if len(replaceResp.Diff["groups"].Remove) != 1 || replaceResp.Diff["groups"].Remove[0] != "grp-1" ||
		len(replaceResp.Diff["northApps"].Remove) != 1 || replaceResp.Diff["northApps"].Remove[0] != "app-1" {
		t.Fatalf("unexpected replace diff: %+v", replaceResp.Diff)
	}

	// Ensure dry-run did not mutate DB.
	conns, err := st.ListConnections(context.Background())
	if err != nil || len(conns) != 1 || conns[0].ID != "conn-1" {
		t.Fatalf("dry-run mutated connections: %+v err=%v", conns, err)
	}
}

func TestDiagnosticsBundleRedactionAndStructure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st, runner := setupConfigAndDiagnosticsStore(t)
	h := NewDiagnosticsHandler("v0.6.0-test", runner, st, nil, nil, nil)

	r := gin.New()
	r.GET("/api/v1/diagnostics/bundle", h.Bundle)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/diagnostics/bundle", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("bundle code=%d body=%s", w.Code, w.Body.String())
	}
	raw := w.Body.String()
	for _, secret := range []string{"super-secret-value", "north-secret-value", "grp-secret-value"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("diagnostic bundle leaked secret %q", secret)
		}
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["version"] != "v0.6.0-test" {
		t.Fatalf("unexpected version: %v", payload["version"])
	}
	for _, key := range []string{"generatedAt", "goVersion", "runtime", "config", "activeAlarms", "ruleRuntimes", "recentAudits"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("missing key %q in diagnostic bundle", key)
		}
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), "jetlinks-edge-diagnostics-") {
		t.Fatalf("unexpected Content-Disposition: %q", w.Header().Get("Content-Disposition"))
	}
}
