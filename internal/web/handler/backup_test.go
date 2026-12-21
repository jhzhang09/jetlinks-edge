package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/config"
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

	h := NewBackupHandler(st)
	r := gin.New()
	r.GET("/api/v1/storage/backups", h.List)
	r.POST("/api/v1/storage/backups", h.Create)
	r.GET("/api/v1/storage/backups/:name", h.Download)
	r.DELETE("/api/v1/storage/backups/:name", h.Delete)

	// Create backup snapshot.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/storage/backups", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("create backup code=%d body=%s", w.Code, w.Body.String())
	}
	var created store.BackupInfo
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Name == "" || created.SizeBytes == 0 {
		t.Fatalf("unexpected backup info: %+v", created)
	}

	// List backups.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/storage/backups", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("list backups code=%d body=%s", w.Code, w.Body.String())
	}
	var listResp struct {
		Supported bool               `json:"supported"`
		Driver    string             `json:"driver"`
		Items     []store.BackupInfo `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if !listResp.Supported || listResp.Driver != "sqlite" || len(listResp.Items) != 1 || listResp.Items[0].Name != created.Name {
		t.Fatalf("unexpected list response: %+v", listResp)
	}

	// Download and verify SQLite magic header.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/storage/backups/"+created.Name, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("download backup code=%d body=%s", w.Code, w.Body.String())
	}
	if !bytes.HasPrefix(w.Body.Bytes(), []byte("SQLite format 3\x00")) {
		t.Fatalf("downloaded backup does not start with SQLite header")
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
