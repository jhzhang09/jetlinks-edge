package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

type stubDriver struct{}

func (d *stubDriver) Name() string                  { return "stub-driver" }
func (d *stubDriver) Connect(context.Context) error { return nil }
func (d *stubDriver) Disconnect() error             { return nil }
func (d *stubDriver) ReadTags(context.Context, []core.Tag) ([]core.TagValue, error) {
	return nil, nil
}
func (d *stubDriver) WriteTag(context.Context, core.Tag, interface{}) error { return nil }
func (d *stubDriver) Status() core.DriverStatus                             { return core.DriverStatus{Connected: true} }

type stubNorth struct{}

func (n *stubNorth) OnMessage(context.Context, core.NorthMessage) error { return nil }
func (n *stubNorth) OnCommand(_ context.Context, cmd core.NorthCommand) (core.NorthCommandReply, error) {
	return core.NorthCommandReply{ID: cmd.ID}, nil
}

func setupBindingTestEnv(t *testing.T) (*gin.Engine, *store.Store, *core.Runner) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, err := store.New(config.StorageConfig{Driver: "sqlite", DSN: "file:" + t.Name() + "?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(); err != nil {
		t.Fatal(err)
	}

	dr := core.NewDriverRegistry()
	dr.RegisterExtension(core.ExtensionDescriptor{
		Type: "stub-driver",
		Name: "Stub Driver",
	}, func(context.Context, string, core.DriverConfig) (core.SouthDriver, error) {
		return &stubDriver{}, nil
	})

	nr := core.NewNorthRegistry()
	nr.RegisterExtension(core.ExtensionDescriptor{
		Type: "jetlinks-mqtt",
		Name: "JetLinks MQTT",
		BindingSchema: []core.ConfigField{
			{Key: "productId", Label: "Product", Type: core.ConfigFieldText, Required: true},
			{Key: "deviceId", Label: "Device", Type: core.ConfigFieldText, Required: true},
		},
	}, func(context.Context, string, core.NorthAppConfig) (core.NorthHandler, error) {
		return &stubNorth{}, nil
	})
	nr.RegisterExtension(core.ExtensionDescriptor{
		Type: "mqtt",
		Name: "MQTT",
		BindingSchema: []core.ConfigField{
			{Key: "uploadTopic", Label: "Upload Topic", Type: core.ConfigFieldText},
			{Key: "qos", Label: "QoS", Type: core.ConfigFieldSelect, Options: []core.ConfigOption{{Label: "0", Value: 0}, {Label: "1", Value: 1}}},
		},
	}, func(context.Context, string, core.NorthAppConfig) (core.NorthHandler, error) {
		return &stubNorth{}, nil
	})

	runner := core.NewRunner(dr, nr, st)
	ctx := context.Background()
	if err := st.SaveConnection(ctx, &core.Connection{ID: "conn-1", Name: "Conn1", Driver: "stub-driver", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveNorthApp(ctx, &core.NorthApp{ID: "jl-1", Name: "JL", Type: "jetlinks-mqtt", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveNorthApp(ctx, &core.NorthApp{ID: "mqtt-1", Name: "MQTT", Type: "mqtt", Enabled: false}); err != nil {
		t.Fatal(err)
	}

	groupH := NewGroupHandler(runner, st)
	bindingH := NewBindingHandler(runner, st)
	r := gin.New()
	r.POST("/groups", groupH.Create)
	r.PUT("/groups/:id", groupH.Update)
	r.GET("/bindings", bindingH.List)
	r.POST("/bindings", bindingH.Create)
	r.PUT("/bindings/:groupId/:northAppId", bindingH.Update)
	r.DELETE("/bindings/:groupId/:northAppId", bindingH.Delete)
	return r, st, runner
}

func doJSONReq(r http.Handler, method, path string, body interface{}) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestGroupAndBindingSchemaValidationCRUD(t *testing.T) {
	r, _, _ := setupBindingTestEnv(t)

	// Invalid mode rejected
	w := doJSONReq(r, http.MethodPost, "/groups", map[string]interface{}{
		"id":           "g-bad-mode",
		"name":         "Bad Mode",
		"connectionId": "conn-1",
		"mode":         "stream",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mode, got %d: %s", w.Code, w.Body.String())
	}

	// Missing jetlinks binding device identity rejected via generic BindingSchema
	w = doJSONReq(r, http.MethodPost, "/groups", map[string]interface{}{
		"id":           "g-missing-dev",
		"name":         "Missing Dev",
		"connectionId": "conn-1",
		"northAppId":   "jl-1",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing binding required fields, got %d: %s", w.Code, w.Body.String())
	}

	// Legacy device fallback succeeds
	w = doJSONReq(r, http.MethodPost, "/groups", map[string]interface{}{
		"id":           "g-1",
		"name":         "Group 1",
		"connectionId": "conn-1",
		"northAppId":   "jl-1",
		"mode":         "poll",
		"device": map[string]interface{}{
			"productId": "p1",
			"deviceId":  "d1",
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with legacy device fallback, got %d: %s", w.Code, w.Body.String())
	}

	// Binding CRUD: POST /bindings -> GET -> PUT -> DELETE
	w = doJSONReq(r, http.MethodPost, "/bindings", map[string]interface{}{
		"groupId":    "g-1",
		"northAppId": "mqtt-1",
		"config": map[string]interface{}{
			"uploadTopic": "/edge/custom/g-1",
			"qos":         1,
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /bindings failed: %d %s", w.Code, w.Body.String())
	}

	// Invalid qos option rejected by BindingSchema
	w = doJSONReq(r, http.MethodPut, "/bindings/g-1/mqtt-1", map[string]interface{}{
		"config": map[string]interface{}{"qos": 9},
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid qos option, got %d: %s", w.Code, w.Body.String())
	}

	w = doJSONReq(r, http.MethodPut, "/bindings/g-1/mqtt-1", map[string]interface{}{
		"config": map[string]interface{}{"uploadTopic": "/edge/v2/g-1", "qos": 0},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /bindings failed: %d %s", w.Code, w.Body.String())
	}

	w = doJSONReq(r, http.MethodGet, "/bindings?groupId=g-1", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /bindings failed: %d %s", w.Code, w.Body.String())
	}
	var listResp struct {
		Items []core.GroupNorthAppBinding `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 2 {
		t.Fatalf("expected 2 bindings, got %+v", listResp.Items)
	}

	w = doJSONReq(r, http.MethodDelete, "/bindings/g-1/mqtt-1", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE /bindings failed: %d %s", w.Code, w.Body.String())
	}
}
