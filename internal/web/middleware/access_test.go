package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func TestMetricsAccessUsesRemotePeer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/metrics", MetricsAccess("localhost", nil), func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	local := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	local.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, local)
	if w.Code != http.StatusOK {
		t.Fatalf("localhost status = %d", w.Code)
	}

	remote := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	remote.RemoteAddr = "203.0.113.8:1234"
	remote.Header.Set("X-Forwarded-For", "127.0.0.1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, remote)
	if w.Code != http.StatusForbidden {
		t.Fatalf("spoofed forwarded status = %d, want 403", w.Code)
	}
}

func TestAuditMutationsFilteringAndPeerIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var recorded []*core.AuditEntry

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", "admin")
		c.Set("role", "admin")
		c.Next()
	})
	r.Use(AuditMutations(func(entry *core.AuditEntry) error {
		recorded = append(recorded, entry)
		return nil
	}))
	ok := func(c *gin.Context) { c.Status(http.StatusOK) }

	api := r.Group("/api/v1")
	api.GET("/groups", ok)
	api.POST("/groups", ok)
	api.PUT("/groups/:id", ok)
	api.DELETE("/groups/:id", ok)
	api.POST("/stream/ticket", ok)
	api.POST("/connections/test", ok)
	api.POST("/tags/:id/read", ok)
	api.POST("/rules/:id/test", ok)
	api.POST("/groups/:id/tags/import", ok)

	calls := []struct {
		method     string
		target     string
		remoteAddr string
		wantAudit  bool
	}{
		{http.MethodGet, "/api/v1/groups", "127.0.0.1:1000", false},
		{http.MethodPost, "/api/v1/stream/ticket", "127.0.0.1:1000", false},
		{http.MethodPost, "/api/v1/connections/test", "127.0.0.1:1000", false},
		{http.MethodPost, "/api/v1/tags/tag-1/read", "127.0.0.1:1000", false},
		{http.MethodPost, "/api/v1/rules/rule-1/test", "127.0.0.1:1000", false},
		{http.MethodPost, "/api/v1/groups/g1/tags/import?dryRun=true", "127.0.0.1:1000", false},
		{http.MethodPost, "/api/v1/groups/g1/tags/import?dryRun=false", "", true},
		{http.MethodPost, "/api/v1/groups", "10.0.0.5:4321", true},
		{http.MethodPut, "/api/v1/groups/g1", "10.0.0.5:4321", true},
		{http.MethodDelete, "/api/v1/groups/g1", "10.0.0.5:4321", true},
	}

	for _, tc := range calls {
		before := len(recorded)
		req := httptest.NewRequest(tc.method, tc.target, nil)
		req.RemoteAddr = tc.remoteAddr
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		gotAudit := len(recorded) == before+1
		if gotAudit != tc.wantAudit {
			t.Fatalf("%s %s: audited=%v, want %v", tc.method, tc.target, gotAudit, tc.wantAudit)
		}
	}

	if len(recorded) != 4 {
		t.Fatalf("recorded len = %d, want 4", len(recorded))
	}
	if recorded[0].ClientIP != "" {
		t.Fatalf("empty RemoteAddr clientIP = %q, want empty string", recorded[0].ClientIP)
	}
	if recorded[1].ClientIP != "10.0.0.5" {
		t.Fatalf("clientIP = %q, want 10.0.0.5", recorded[1].ClientIP)
	}
}
