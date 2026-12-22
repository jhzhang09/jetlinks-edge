package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestExtendRequestDeadlinesPreventsShortServerTimeout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/slow", func(c *gin.Context) {
		extendRequestReadDeadline(c, 2*time.Second)
		extendRequestWriteDeadline(c, 2*time.Second)
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			c.String(http.StatusInternalServerError, err.Error())
			return
		}
		time.Sleep(200 * time.Millisecond)
		c.String(http.StatusOK, "ok:%s", string(body))
	})

	srv := httptest.NewUnstartedServer(r)
	srv.Config.ReadTimeout = 80 * time.Millisecond
	srv.Config.WriteTimeout = 80 * time.Millisecond
	srv.Start()
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/slow", "text/plain", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("POST /slow failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(data) != "ok:payload" {
		t.Fatalf("status=%d body=%q, want 200 ok:payload", resp.StatusCode, string(data))
	}
}
