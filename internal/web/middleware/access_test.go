package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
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
