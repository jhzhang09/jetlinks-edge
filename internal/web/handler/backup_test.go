package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

func TestSQLiteBackupLifecycleAndPathSafety(t *testing.T) {
	gin.SetMode(gin.TestMode)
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
	st.SetBackupDir(t.TempDir())

	ctx := context.Background()
	if err := st.SaveConnection(ctx, &core.Connection{
		ID:      "c1",
		Name:    "Before Backup",
		Driver:  "modbus-tcp",
		Enabled: true,
		Config:  map[string]interface{}{"host": "127.0.0.1"},
	}); err != nil {
		t.Fatal(err)
	}

	h := NewBackupHandler(st, nil, nil)
	m := NewMetricsHandler(nil, st, nil, nil)
	r := gin.New()
	r.GET("/api/v1/storage/backups", h.List)
	r.POST("/api/v1/storage/backups", h.Create)
	r.POST("/api/v1/storage/backups/upload", h.Upload)
	r.POST("/api/v1/storage/backups/:name/restore", h.Restore)
	r.GET("/api/v1/storage/backups/:name", h.Download)
	r.DELETE("/api/v1/storage/backups/:name", h.Delete)
	r.GET("/metrics", m.Metrics)

	// Create backup snapshot.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/storage/backups", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("create backup code=%d body=%s", w.Code, w.Body.String())
	}
	var created store.BackupInfo
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.Name == "" || created.SizeBytes == 0 {
		t.Fatalf("unexpected backup info: %+v", created)
	}

	// List backups includes status.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/storage/backups", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("list backup code=%d body=%s", w.Code, w.Body.String())
	}
	var listResp struct {
		Supported bool               `json:"supported"`
		Driver    string             `json:"driver"`
		Status    store.BackupStatus `json:"status"`
		Items     []store.BackupInfo `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if !listResp.Supported || listResp.Driver != "sqlite" || listResp.Status.CreatedTotal != 1 || len(listResp.Items) != 1 || listResp.Items[0].Name != created.Name {
		t.Fatalf("unexpected list response: %+v", listResp)
	}

	// Download and verify SQLite magic header.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/storage/backups/"+created.Name, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("download backup code=%d body=%s", w.Code, w.Body.String())
	}
	snapBytes := append([]byte(nil), w.Body.Bytes()...)
	if !bytes.HasPrefix(snapBytes, []byte("SQLite format 3\x00")) {
		t.Fatalf("downloaded backup does not start with SQLite header")
	}

	// Upload valid snapshot via multipart form.
	uploadMultipart := func(filename string, data []byte) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(fw, bytes.NewReader(data))
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/storage/backups/upload", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	w = uploadMultipart("remote-copy.db", snapBytes)
	if w.Code != http.StatusOK {
		t.Fatalf("upload valid backup code=%d body=%s", w.Code, w.Body.String())
	}
	var uploaded store.BackupInfo
	if err := json.Unmarshal(w.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(uploaded.Name, "uploaded-") {
		t.Fatalf("unexpected uploaded backup name: %+v", uploaded)
	}

	// Reject invalid upload payload.
	w = uploadMultipart("corrupt.db", []byte("not-sqlite"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid backup upload, got %d body=%s", w.Code, w.Body.String())
	}

	// Mutate DB then restore from snapshot.
	if err := st.SaveConnection(ctx, &core.Connection{
		ID:      "c2",
		Name:    "After Backup",
		Driver:  "modbus-tcp",
		Enabled: true,
		Config:  map[string]interface{}{"host": "10.0.0.2"},
	}); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/storage/backups/"+uploaded.Name+"/restore", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("restore backup code=%d body=%s", w.Code, w.Body.String())
	}
	var restoreRes store.RestoreResult
	if err := json.Unmarshal(w.Body.Bytes(), &restoreRes); err != nil {
		t.Fatal(err)
	}
	if restoreRes.PreRestoreBackup == "" || restoreRes.TablesRestored == 0 {
		t.Fatalf("unexpected restore result: %+v", restoreRes)
	}
	conns, err := st.ListConnections(ctx)
	if err != nil || len(conns) != 1 || conns[0].ID != "c1" {
		t.Fatalf("expected DB reverted to c1 only, got %+v err=%v", conns, err)
	}

	// Verify /metrics includes backup metrics.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "jetlinks_edge_backups_total") {
		t.Fatalf("expected backup metric in /metrics, code=%d body=%s", w.Code, w.Body.String())
	}

	// Reject path traversal (encoded slash may be rejected by router with 404 before handler).
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/storage/backups/..%2Fsecret.db", nil))
	if w.Code != http.StatusBadRequest && w.Code != http.StatusNotFound {
		t.Fatalf("expected 400 or 404 on slash path traversal, got %d", w.Code)
	}
	for _, bad := range []string{"..secret.db", "..%5Csecret.db", "bad.txt"} {
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/storage/backups/"+bad, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on invalid backup name %q, got %d", bad, w.Code)
		}
	}

	// Reject non-existent backup.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/v1/storage/backups/missing-123.db", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on missing delete, got %d", w.Code)
	}

	// Delete created backup.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/v1/storage/backups/"+created.Name, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("delete backup code=%d body=%s", w.Code, w.Body.String())
	}
}
