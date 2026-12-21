package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

func newTestHistoryStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.New(config.StorageConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}
	return st
}

func TestAuditHandlerListFilteringAndPrune(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st := newTestHistoryStore(t)
	st.SetAuditPolicy(0, 0)
	ctx := context.Background()

	now := time.Now().UTC()
	entries := []*core.AuditEntry{
		{Time: now.Add(-40 * 24 * time.Hour), Username: "old", Role: "admin", Method: "POST", Path: "/api/v1/old", Status: 200, ClientIP: "127.0.0.1"},
		{Time: now.Add(-2 * time.Hour), Username: "alice", Role: "admin", Method: "POST", Path: "/api/v1/groups", Status: 201, ClientIP: "10.0.0.1"},
		{Time: now.Add(-1 * time.Hour), Username: "bob", Role: "admin", Method: "DELETE", Path: "/api/v1/groups/g1", Status: 200, ClientIP: "10.0.0.2"},
		{Time: now.Add(-30 * time.Minute), Username: "alice", Role: "admin", Method: "PUT", Path: "/api/v1/tags/t1", Status: 400, ClientIP: "10.0.0.1"},
	}
	for _, entry := range entries {
		if err := st.InsertAudit(ctx, entry); err != nil {
			t.Fatalf("InsertAudit: %v", err)
		}
	}

	h := NewAuditHandler(st)
	r := gin.New()
	r.GET("/api/v1/audit", h.List)

	query := func(target string) (int, []core.AuditEntry) {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			return w.Code, nil
		}
		var body struct {
			Items []core.AuditEntry `json:"items"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return w.Code, body.Items
	}

	if code, items := query("/api/v1/audit?username=ali"); code != http.StatusOK || len(items) != 2 {
		t.Fatalf("username filter: code=%d len=%d", code, len(items))
	}
	if code, items := query("/api/v1/audit?method=delete"); code != http.StatusOK || len(items) != 1 || items[0].Username != "bob" {
		t.Fatalf("method filter: code=%d items=%+v", code, items)
	}
	if code, items := query("/api/v1/audit?path=tags/t1&status=400"); code != http.StatusOK || len(items) != 1 || items[0].Status != 400 {
		t.Fatalf("path+status filter: code=%d items=%+v", code, items)
	}
	if code, items := query("/api/v1/audit?limit=2"); code != http.StatusOK || len(items) != 2 {
		t.Fatalf("limit filter: code=%d len=%d", code, len(items))
	}
	if code, _ := query("/api/v1/audit?status=bad"); code != http.StatusBadRequest {
		t.Fatalf("invalid status code = %d, want 400", code)
	}

	// Retention prune drops the 40-day-old row.
	if err := st.PruneAudits(ctx, now.Add(-30*24*time.Hour), 0); err != nil {
		t.Fatalf("PruneAudits retention: %v", err)
	}
	if _, items := query("/api/v1/audit?limit=10"); len(items) != 3 {
		t.Fatalf("after retention prune len = %d, want 3", len(items))
	}

	// Row-cap prune keeps only the 2 newest rows.
	if err := st.PruneAudits(ctx, time.Time{}, 2); err != nil {
		t.Fatalf("PruneAudits maxRows: %v", err)
	}
	if _, items := query("/api/v1/audit?limit=10"); len(items) != 2 {
		t.Fatalf("after maxRows prune len = %d, want 2", len(items))
	}
	if items, _ := st.ListAudits(ctx, 10); len(items) != 2 || items[0].Path != "/api/v1/tags/t1" || items[1].Path != "/api/v1/groups/g1" {
		t.Fatalf("unexpected remaining audit rows: %+v", items)
	}
}

func TestHistoryHandlerListByGroup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st := newTestHistoryStore(t)
	ctx := context.Background()

	now := time.Now().UTC().Truncate(time.Second)
	if err := st.InsertHistory(ctx, []core.HistorySample{
		{GroupID: "g1", TagID: "t1", Name: "temp", ValueJSON: "23.5", Quality: "good", SampledAt: now.Add(-10 * time.Minute)},
		{GroupID: "g1", TagID: "t1", Name: "temp", ValueJSON: "24.0", Quality: "good", SampledAt: now},
	}); err != nil {
		t.Fatalf("InsertHistory: %v", err)
	}

	h := NewHistoryHandler(st)
	r := gin.New()
	r.GET("/api/v1/groups/:id/history", h.ListByGroup)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/groups/g1/history?since="+now.Add(-5*time.Minute).Format(time.RFC3339), nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("history status = %d", w.Code)
	}
	var body struct {
		Items []core.HistorySample `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if len(body.Items) != 1 || body.Items[0].Value != 24.0 {
		t.Fatalf("unexpected history items: %+v", body.Items)
	}

	bad := httptest.NewRequest(http.MethodGet, "/api/v1/groups/g1/history?since=not-rfc3339", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, bad)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid since status = %d, want 400", w.Code)
	}
}

func TestHistoryHandlerFilterAndExport(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st := newTestHistoryStore(t)
	ctx := context.Background()

	now := time.Now().UTC().Truncate(time.Second)
	if err := st.InsertHistory(ctx, []core.HistorySample{
		{GroupID: "g1", TagID: "t1", Name: "temp", ValueJSON: "21.0", Quality: "good", SampledAt: now.Add(-20 * time.Minute)},
		{GroupID: "g1", TagID: "t1", Name: "temp", ValueJSON: "22.5", Quality: "good", SampledAt: now.Add(-10 * time.Minute)},
		{GroupID: "g1", TagID: "t1", Name: "temp", ValueJSON: "null", Quality: "bad", Error: "timeout", SampledAt: now.Add(-5 * time.Minute)},
		{GroupID: "g1", TagID: "t2", Name: "press", ValueJSON: "1.2", Quality: "good", SampledAt: now.Add(-2 * time.Minute)},
	}); err != nil {
		t.Fatalf("InsertHistory: %v", err)
	}

	h := NewHistoryHandler(st)
	r := gin.New()
	r.GET("/api/v1/groups/:id/history", h.ListByGroup)
	r.GET("/api/v1/groups/:id/history/export", h.ExportByGroup)

	// tagId + quality + from/to filter
	url := "/api/v1/groups/g1/history?tagId=t1&quality=good&from=" + now.Add(-15*time.Minute).Format(time.RFC3339) + "&to=" + now.Add(-8*time.Minute).Format(time.RFC3339)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("filtered history code = %d", w.Code)
	}
	var body struct {
		Items []core.HistorySample `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Items) != 1 || body.Items[0].Value != 22.5 {
		t.Fatalf("unexpected filtered items: %+v", body.Items)
	}

	// CSV export
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/groups/g1/history/export?format=csv&tagId=t1&quality=bad", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("csv export code = %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("unexpected csv content-type: %q", ct)
	}
	if got := w.Body.String(); got == "" || got[:9] != "sampledAt" {
		t.Fatalf("unexpected csv body: %q", got)
	}

	// JSON export
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/groups/g1/history/export?format=json&tagId=t2", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("json export code = %d", w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode json export: %v", err)
	}
	if len(body.Items) != 1 || body.Items[0].Name != "press" {
		t.Fatalf("unexpected json export items: %+v", body.Items)
	}

	// Bad format
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/groups/g1/history/export?format=xml", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unsupported format code = %d, want 400", w.Code)
	}
}
