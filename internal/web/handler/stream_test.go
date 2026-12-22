package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/auth"
	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

func TestStreamHandlerTicketAndClientCaps(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewStreamHandler(nil)
	h.maxTickets = 2
	h.maxClients = 1

	r := gin.New()
	r.POST("/ticket", h.IssueTicket)
	r.GET("/stream", h.StreamValues)

	issue := func() (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/ticket", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var body map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		tok, _ := body["ticket"].(string)
		return rec.Code, tok
	}

	code1, tok1 := issue()
	code2, tok2 := issue()
	code3, _ := issue()
	if code1 != http.StatusOK || code2 != http.StatusOK {
		t.Fatalf("expected first two tickets to succeed, got %d, %d", code1, code2)
	}
	if code3 != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when pending tickets exceed cap, got %d", code3)
	}

	// Open first SSE stream occupying the single active client slot.
	ctx1, cancel1 := context.WithCancel(context.Background())
	req1 := httptest.NewRequest(http.MethodGet, "/stream?ticket="+tok1, nil).WithContext(ctx1)
	rec1 := httptest.NewRecorder()
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		r.ServeHTTP(rec1, req1)
	}()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		active := h.activeClients
		h.mu.Unlock()
		if active == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Second SSE stream should be rejected with 429 while first is active.
	req2 := httptest.NewRequest(http.MethodGet, "/stream?ticket="+tok2, nil)
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when active SSE clients reach cap, got %d", rec2.Code)
	}

	// Closing first stream releases the slot and allows issuing/connecting again.
	cancel1()
	<-done1

	code4, tok4 := issue()
	if code4 != http.StatusOK || tok4 == "" {
		t.Fatalf("expected ticket issuance to recover, got %d", code4)
	}
	ctx4, cancel4 := context.WithCancel(context.Background())
	cancel4()
	req4 := httptest.NewRequest(http.MethodGet, "/stream?ticket="+tok4, nil).WithContext(ctx4)
	rec4 := httptest.NewRecorder()
	r.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("expected stream slot to be reusable after disconnect, got %d", rec4.Code)
	}
}

func TestStreamHandlerWithAuthRevocationAndCap(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st, err := store.New(config.StorageConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := st.SeedDefaultUser("admin", "strong-pass-1"); err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st, "test-secret-key-12345", time.Hour, false)
	h := NewStreamHandlerWithAuth(nil, authSvc)
	h.maxTickets = 1

	_, u, err := authSvc.Login(context.Background(), "admin", "strong-pass-1")
	if err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.POST("/ticket", func(c *gin.Context) {
		if c.Query("noauth") == "" {
			c.Set("claims", &auth.Claims{UserID: u.ID, Username: u.Username, Role: u.Role, TokenVersion: u.TokenVersion})
		}
		h.IssueTicket(c)
	})
	r.GET("/stream", h.StreamValues)

	issue := func(suffix string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/ticket"+suffix, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var body map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		tok, _ := body["ticket"].(string)
		return rec.Code, tok
	}

	if code, _ := issue("?noauth=1"); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when claims missing, got %d", code)
	}
	code1, tok1 := issue("")
	if code1 != http.StatusOK || tok1 == "" {
		t.Fatalf("expected first ticket to succeed, got %d", code1)
	}
	if code2, _ := issue(""); code2 != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when maxTickets reached, got %d", code2)
	}

	// Logout invalidates the already-issued SSE ticket before consumption.
	if err := authSvc.Logout(context.Background(), u.ID); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/stream?ticket="+tok1, nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for ticket revoked by logout, got %d", rec.Code)
	}

	// Password change also invalidates an already-issued ticket.
	if err := st.BumpUserTokenVersion(context.Background(), u.ID); err != nil {
		t.Fatal(err)
	}
	_, u2, err := authSvc.Login(context.Background(), "admin", "strong-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	r2 := gin.New()
	r2.POST("/ticket", func(c *gin.Context) {
		c.Set("claims", &auth.Claims{UserID: u2.ID, Username: u2.Username, Role: u2.Role, TokenVersion: u2.TokenVersion})
		h.IssueTicket(c)
	})
	r2.GET("/stream", h.StreamValues)
	recIssue := httptest.NewRecorder()
	r2.ServeHTTP(recIssue, httptest.NewRequest(http.MethodPost, "/ticket", nil))
	var body map[string]interface{}
	_ = json.Unmarshal(recIssue.Body.Bytes(), &body)
	tokPwd, _ := body["ticket"].(string)
	if err := authSvc.ChangePassword(context.Background(), u2.ID, "strong-pass-1", "strong-pass-2"); err != nil {
		t.Fatal(err)
	}
	recStream := httptest.NewRecorder()
	r2.ServeHTTP(recStream, httptest.NewRequest(http.MethodGet, "/stream?ticket="+tokPwd, nil))
	if recStream.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for ticket revoked by password change, got %d", recStream.Code)
	}
}
