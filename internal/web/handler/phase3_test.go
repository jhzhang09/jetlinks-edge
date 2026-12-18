package handler

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

type phase3Driver struct{}

func (d *phase3Driver) Name() string                  { return "phase3-driver" }
func (d *phase3Driver) Connect(context.Context) error { return nil }
func (d *phase3Driver) Disconnect() error             { return nil }
func (d *phase3Driver) ReadTags(context.Context, []core.Tag) ([]core.TagValue, error) {
	return nil, nil
}
func (d *phase3Driver) WriteTag(context.Context, core.Tag, interface{}) error { return nil }
func (d *phase3Driver) Status() core.DriverStatus                             { return core.DriverStatus{Connected: true} }
func (d *phase3Driver) ValidateTag(t core.Tag) error {
	if strings.TrimSpace(string(t.Address)) == "" {
		return errors.New("address required")
	}
	return nil
}
func (d *phase3Driver) Browse(_ context.Context, nodeID string) ([]core.NodeItem, error) {
	return []core.NodeItem{{ID: "ns=2;s=Node1", Name: "Node1", Folder: false}}, nil
}

func setupPhase3Env(t *testing.T) (*gin.Engine, *store.Store, *core.Runner, *core.AlarmManager, *core.RuleEngine) {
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
		Type: "phase3-driver",
		Name: "Phase3 Driver",
		ConnectionSchema: []core.ConfigField{
			{Key: "token", Label: "Token", Type: core.ConfigFieldPassword},
		},
		ConfigSchema: []core.ConfigField{
			{Key: "unitId", Label: "Unit", Type: core.ConfigFieldNumber, DefaultValue: 1},
		},
	}, func(context.Context, string, core.DriverConfig) (core.SouthDriver, error) {
		return &phase3Driver{}, nil
	})
	nr := core.NewNorthRegistry()

	runner := core.NewRunner(dr, nr, st)
	alarms := core.NewAlarmManager(st, runner.EventBus())
	if err := alarms.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(alarms.Stop)

	rules := core.NewRuleEngine(st, runner, alarms, runner.EventBus())
	if err := rules.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rules.Stop)

	ctx := context.Background()
	if err := st.SaveConnection(ctx, &core.Connection{
		ID:      "conn-1",
		Name:    "Conn1",
		Driver:  "phase3-driver",
		Enabled: false,
		Config:  map[string]interface{}{"token": "top-secret"},
	}); err != nil {
		t.Fatal(err)
	}

	groupH := NewGroupHandler(runner, st)
	tagH := NewTagHandler(runner, st)
	tplH := NewTemplateHandler(runner, st)
	cfgH := NewConfigIOHandler(runner, st, rules)
	almH := NewAlarmHandler(alarms, st)
	ruleH := NewRuleHandler(rules, runner, st)
	streamH := NewStreamHandler(runner)
	connH := NewConnectionHandler(runner, st)
	metricsH := NewMetricsHandler(runner, st, alarms, rules)

	r := gin.New()
	r.GET("/templates", tplH.List)
	r.POST("/templates", tplH.Create)
	r.POST("/templates/:id/apply", tplH.Apply)
	r.POST("/groups/:id/save-template", tplH.SaveFromGroup)
	r.POST("/groups/:id/tags/batch", tagH.Batch)
	r.POST("/groups/:id/tags/import", tagH.Import)
	r.GET("/groups/:id/tags/export", tagH.Export)
	r.GET("/groups/:id", groupH.Get)
	r.GET("/config/export", cfgH.Export)
	r.POST("/config/import", cfgH.Import)
	r.GET("/alarms", almH.List)
	r.POST("/alarms/:id/ack", almH.Ack)
	r.POST("/alarms/:id/resolve", almH.Resolve)
	r.POST("/rules", ruleH.Create)
	r.POST("/rules/:id/test", ruleH.Test)
	r.POST("/stream/ticket", streamH.IssueTicket)
	r.GET("/stream/values", streamH.StreamValues)
	r.GET("/connections/:id/trace", connH.GetTrace)
	r.POST("/connections/:id/trace", connH.ToggleTrace)
	r.DELETE("/connections/:id/trace", connH.ClearTrace)
	r.GET("/connections/:id/browse", connH.Browse)
	r.GET("/metrics", metricsH.Metrics)

	return r, st, runner, alarms, rules
}

func TestTemplatesBatchImportExportAndConfigIO(t *testing.T) {
	r, st, _, _, _ := setupPhase3Env(t)

	// 1. Create template and apply with addressOffset
	w := doJSONReq(r, http.MethodPost, "/templates", map[string]interface{}{
		"id":          "tpl-meter",
		"name":        "Power Meter",
		"driver":      "phase3-driver",
		"groupConfig": map[string]interface{}{"unitId": 2},
		"tags": []map[string]interface{}{
			{"name": "volt", "address": "40001", "type": "float32", "access": "ro", "decimal": 0.1},
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("Create template failed: %d %s", w.Code, w.Body.String())
	}

	w = doJSONReq(r, http.MethodPost, "/templates/tpl-meter/apply", map[string]interface{}{
		"connectionId":  "conn-1",
		"groupId":       "g-meter-2",
		"name":          "Meter #2",
		"addressOffset": 100,
		"enabled":       false,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("Apply template failed: %d %s", w.Code, w.Body.String())
	}
	var applied struct {
		Group core.Group `json:"group"`
		Tags  []core.Tag `json:"tags"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &applied); err != nil {
		t.Fatal(err)
	}
	if applied.Group.ID != "g-meter-2" || len(applied.Tags) != 1 || applied.Tags[0].Address != "40101" {
		t.Fatalf("expected offset address 40101, got %+v", applied)
	}

	// 2. CSV Import dryRun=true does not mutate DB, then real CSV import succeeds
	csvBody := "name,address,dataType,access,unit,decimal,bias,precision,deadband,reportOnChange,minReportIntervalMs,byteOrder,unitId,bit,length\ncurr,40102,float32,ro,A,0.1,0,2,0.5,true,1000,ABCD,2,,\n"
	w = doJSONReq(r, http.MethodPost, "/groups/g-meter-2/tags/import?dryRun=true", map[string]interface{}{
		"format":  "csv",
		"content": csvBody,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("Import dryRun failed: %d %s", w.Code, w.Body.String())
	}
	tagsBefore, _ := st.ListTagsByGroup(context.Background(), "g-meter-2")
	if len(tagsBefore) != 1 {
		t.Fatalf("expected dryRun not to persist tags, got %d", len(tagsBefore))
	}

	w = doJSONReq(r, http.MethodPost, "/groups/g-meter-2/tags/import", map[string]interface{}{
		"format":  "csv",
		"content": csvBody,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("Import csv failed: %d %s", w.Code, w.Body.String())
	}
	tagsAfter, _ := st.ListTagsByGroup(context.Background(), "g-meter-2")
	if len(tagsAfter) != 2 {
		t.Fatalf("expected 2 tags after CSV import, got %d", len(tagsAfter))
	}

	// 3. Export CSV & SaveFromGroup
	w = doJSONReq(r, http.MethodGet, "/groups/g-meter-2/tags/export?format=csv", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "curr,40102,float32") {
		t.Fatalf("unexpected CSV export: %d %s", w.Code, w.Body.String())
	}
	w = doJSONReq(r, http.MethodPost, "/groups/g-meter-2/save-template", map[string]interface{}{"name": "SnapshotTpl"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "SnapshotTpl") {
		t.Fatalf("SaveFromGroup failed: %d %s", w.Code, w.Body.String())
	}

	// 4. Config Export redacts sensitive field, Config Import preserves secret on merge
	w = doJSONReq(r, http.MethodGet, "/config/export", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), core.MaskedSecret) {
		t.Fatalf("expected masked secret in config export, got %d %s", w.Code, w.Body.String())
	}
	var bundle GatewayConfigBundle
	_ = json.Unmarshal(w.Body.Bytes(), &bundle)
	w = doJSONReq(r, http.MethodPost, "/config/import?mode=merge", bundle)
	if w.Code != http.StatusOK {
		t.Fatalf("Config import merge failed: %d %s", w.Code, w.Body.String())
	}
	conn, _ := st.GetConnection(context.Background(), "conn-1")
	if conn.Config["token"] != "top-secret" {
		t.Fatalf("expected existing secret preserved across redacted merge import, got %v", conn.Config["token"])
	}
}

func TestAlarmsRulesSSETraceAndMetrics(t *testing.T) {
	r, st, runner, alarms, _ := setupPhase3Env(t)
	ctx := context.Background()

	// Seed alarm and test ACK/Resolve
	alm, err := alarms.Raise(ctx, core.AlarmRecord{
		DedupeKey:  "group:g1:offline",
		SourceType: "group",
		SourceID:   "g1",
		SourceName: "G1",
		Severity:   core.AlarmSeverityCritical,
		Message:    "offline",
	})
	if err != nil {
		t.Fatal(err)
	}
	if w := doJSONReq(r, http.MethodPost, "/alarms/"+alm.ID+"/ack", nil); w.Code != http.StatusOK {
		t.Fatalf("ack alarm failed: %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodPost, "/alarms/"+alm.ID+"/resolve", nil); w.Code != http.StatusOK {
		t.Fatalf("resolve alarm failed: %d %s", w.Code, w.Body.String())
	}

	// Rule CRUD + Dry-run Test
	w := doJSONReq(r, http.MethodPost, "/rules", map[string]interface{}{
		"id":         "r-overtemp",
		"name":       "OverTemp",
		"enabled":    true,
		"logic":      "and",
		"conditions": []map[string]interface{}{{"tagName": "temp", "operator": "gt", "threshold": 50}},
		"actions":    []map[string]interface{}{{"type": "log", "message": "too hot"}},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("create rule failed: %d %s", w.Code, w.Body.String())
	}
	w = doJSONReq(r, http.MethodPost, "/rules/r-overtemp/test", map[string]interface{}{
		"values": map[string]interface{}{"temp": 65},
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"matched":true`) {
		t.Fatalf("rule dry-run test failed: %d %s", w.Code, w.Body.String())
	}

	// Packet trace endpoints
	if w := doJSONReq(r, http.MethodPost, "/connections/conn-1/trace", map[string]bool{"enabled": true}); w.Code != http.StatusOK {
		t.Fatalf("toggle trace failed: %d", w.Code)
	}
	runner.Tracer().Record("conn-1", "tx", []byte{0x01, 0x03, 0x00, 0x00}, "read")
	if w := doJSONReq(r, http.MethodGet, "/connections/conn-1/trace", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "01 03 00 00") {
		t.Fatalf("expected recorded trace frame, got %d %s", w.Code, w.Body.String())
	}
	if w := doJSONReq(r, http.MethodDelete, "/connections/conn-1/trace", nil); w.Code != http.StatusOK {
		t.Fatalf("clear trace failed: %d", w.Code)
	}
	// Browse connection endpoint (driver implements NodeBrowser)
	_ = st.SaveConnection(ctx, &core.Connection{ID: "conn-1", Name: "Conn1", Driver: "phase3-driver", Enabled: true})

	// SSE ticket issuance, live sample streaming, and single-use rejection
	w = doJSONReq(r, http.MethodPost, "/stream/ticket", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("issue ticket failed: %d %s", w.Code, w.Body.String())
	}
	var ticketResp struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &ticketResp)

	ts := httptest.NewServer(r)
	defer ts.Close()

	// Reuse same ticket fails with 401
	resp1, err := http.Get(ts.URL + "/stream/values?ticket=" + ticketResp.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 SSE stream, got %d", resp1.StatusCode)
	}

	lineCh := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(resp1.Body)
		for sc.Scan() {
			lineCh <- sc.Text()
		}
	}()

	// Verify initial snapshot event arrived
	gotSnapshot := false
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		select {
		case ln := <-lineCh:
			if strings.Contains(ln, "event: snapshot") {
				gotSnapshot = true
			}
		default:
			time.Sleep(10 * time.Millisecond)
		}
		if gotSnapshot {
			break
		}
	}
	if !gotSnapshot {
		_ = resp1.Body.Close()
		t.Fatal("expected initial snapshot SSE event")
	}

	// Publish live SampleBatch and confirm streamed
	runner.EventBus().Publish("group/data/g1", core.Event{
		Topic:     "group/data/g1",
		Timestamp: time.Now(),
		Payload:   core.SampleBatch{GroupID: "g1", Values: []core.TagValue{{TagID: "t1", Name: "temp", Value: 22.5, Quality: core.QualityGood}}},
	})
	gotSample := false
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		select {
		case ln := <-lineCh:
			if strings.Contains(ln, "22.5") {
				gotSample = true
			}
		default:
			time.Sleep(10 * time.Millisecond)
		}
		if gotSample {
			break
		}
	}
	_ = resp1.Body.Close()
	if !gotSample {
		t.Fatal("expected live SSE sample event")
	}

	// Consumed ticket rejected on second attempt
	respReuse, err := http.Get(ts.URL + "/stream/values?ticket=" + ticketResp.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	_ = respReuse.Body.Close()
	if respReuse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected reused ticket rejected with 401, got %d", respReuse.StatusCode)
	}

	// Prometheus /metrics
	w = doJSONReq(r, http.MethodGet, "/metrics", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "jetlinks_edge_rules_enabled_total 1") || !strings.Contains(w.Body.String(), "go_goroutines") {
		t.Fatalf("unexpected /metrics output: %d\n%s", w.Code, w.Body.String())
	}
}
