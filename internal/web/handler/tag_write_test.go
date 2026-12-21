package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

type apiWriteTestDriver struct {
	mu      sync.Mutex
	writes  []interface{}
	readVal interface{}
}

func (d *apiWriteTestDriver) Name() string                  { return "api-write-test" }
func (d *apiWriteTestDriver) Connect(context.Context) error { return nil }
func (d *apiWriteTestDriver) Disconnect() error             { return nil }
func (d *apiWriteTestDriver) Status() core.DriverStatus     { return core.DriverStatus{Connected: true} }
func (d *apiWriteTestDriver) ReadTags(_ context.Context, tags []core.Tag) ([]core.TagValue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return []core.TagValue{{
		TagID:   tags[0].ID,
		Name:    tags[0].Name,
		Value:   d.readVal,
		Quality: core.QualityGood,
	}}, nil
}
func (d *apiWriteTestDriver) WriteTag(_ context.Context, _ core.Tag, value interface{}) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.writes = append(d.writes, value)
	d.readVal = value
	return nil
}
func (d *apiWriteTestDriver) snapshotWrites() []interface{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]interface{}(nil), d.writes...)
}

func TestTagWriteAPIOptionsValidationAndReadBack(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st, err := store.New(config.StorageConfig{
		Driver: "sqlite",
		DSN:    "file:" + t.Name() + "?mode=memory&cache=shared",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	drvReg := core.NewDriverRegistry()
	drv := &apiWriteTestDriver{readVal: false}
	drvReg.RegisterExtension(core.ExtensionDescriptor{
		Type:         "api-write-test",
		Name:         "API Write Test",
		Capabilities: []string{"polling", "read", "write"},
	}, func(context.Context, string, core.DriverConfig) (core.SouthDriver, error) {
		return drv, nil
	})
	runner := core.NewRunner(drvReg, core.NewNorthRegistry(), st)
	ctx := context.Background()

	conn := &core.Connection{ID: "c1", Name: "C1", Driver: "api-write-test", Enabled: true, Config: map[string]interface{}{}}
	if err := st.SaveConnection(ctx, conn); err != nil {
		t.Fatal(err)
	}
	grp := &core.Group{ID: "g1", Name: "G1", ConnectionID: "c1", IntervalMs: 60000, Enabled: true, Config: map[string]interface{}{}}
	if err := st.SaveGroup(ctx, grp); err != nil {
		t.Fatal(err)
	}
	minV, maxV := 0.0, 100.0
	tags := []*core.Tag{
		{ID: "t-bool", GroupID: "g1", Name: "switch", Type: core.TypeBool, Access: core.AccessRW, Config: map[string]interface{}{}},
		{ID: "t-num", GroupID: "g1", Name: "level", Type: core.TypeFloat64, Access: core.AccessRW, WriteMin: &minV, WriteMax: &maxV, Config: map[string]interface{}{}},
		{ID: "t-ro", GroupID: "g1", Name: "sensor", Type: core.TypeFloat64, Access: core.AccessRO, Config: map[string]interface{}{}},
	}
	for _, tg := range tags {
		if err := st.SaveTag(ctx, tg); err != nil {
			t.Fatal(err)
		}
	}
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Stop)

	h := NewTagHandler(runner, st)
	r := gin.New()
	r.POST("/api/v1/groups/:id/tags", h.Create)
	r.POST("/api/v1/tags/:id/write", h.Write)

	doJSON := func(method, path string, body interface{}) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// Reject inverted writeMin/writeMax on create.
	w := doJSON(http.MethodPost, "/api/v1/groups/g1/tags", map[string]interface{}{
		"name":     "bad-bounds",
		"type":     "float64",
		"access":   "rw",
		"writeMin": 50,
		"writeMax": 10,
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on inverted bounds, got %d body=%s", w.Code, w.Body.String())
	}

	// Basic write defaults readBack=true.
	w = doJSON(http.MethodPost, "/api/v1/tags/t-num/write", map[string]interface{}{"value": 42.5})
	if w.Code != http.StatusOK {
		t.Fatalf("write t-num code=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		ID       string         `json:"id"`
		Written  bool           `json:"written"`
		ReadBack *core.TagValue `json:"readBack"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Written || resp.ReadBack == nil || resp.ReadBack.Value != 42.5 {
		t.Fatalf("expected immediate readBack=42.5, got %+v", resp)
	}

	// Out-of-range write returns 400.
	w = doJSON(http.MethodPost, "/api/v1/tags/t-num/write", map[string]interface{}{"value": 150})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on out-of-range write, got %d body=%s", w.Code, w.Body.String())
	}

	// Read-only tag returns 403.
	w = doJSON(http.MethodPost, "/api/v1/tags/t-ro/write", map[string]interface{}{"value": 1})
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on read-only write, got %d body=%s", w.Code, w.Body.String())
	}

	// Invalid pulseMs returns 400.
	w = doJSON(http.MethodPost, "/api/v1/tags/t-bool/write", map[string]interface{}{"value": true, "pulseMs": 999999})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid pulseMs, got %d body=%s", w.Code, w.Body.String())
	}

	// Pulse write succeeds and returns pulseMs + resetValue.
	drv.mu.Lock()
	drv.writes = nil
	drv.mu.Unlock()
	w = doJSON(http.MethodPost, "/api/v1/tags/t-bool/write", map[string]interface{}{"value": true, "pulseMs": 30})
	if w.Code != http.StatusOK {
		t.Fatalf("pulse write code=%d body=%s", w.Code, w.Body.String())
	}
	var pulseResp struct {
		Written    bool        `json:"written"`
		PulseMs    int         `json:"pulseMs"`
		ResetValue interface{} `json:"resetValue"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &pulseResp); err != nil {
		t.Fatal(err)
	}
	if !pulseResp.Written || pulseResp.PulseMs != 30 || pulseResp.ResetValue != false {
		t.Fatalf("unexpected pulse response: %+v", pulseResp)
	}
	if ws := drv.snapshotWrites(); len(ws) != 2 || ws[0] != true || ws[1] != false {
		t.Fatalf("expected driver writes [true false], got %+v", ws)
	}
}
