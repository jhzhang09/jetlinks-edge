package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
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
