package handler

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

const (
	streamTicketTTL         = 30 * time.Second
	defaultMaxStreamTickets = 128
	defaultMaxStreamClients = 64
)

// StreamHandler 提供基于一次性短期 Ticket 鉴权的 SSE 实时数据与告警推流。
type StreamHandler struct {
	runner        *core.Runner
	mu            sync.Mutex
	tickets       map[string]time.Time
	keepalive     time.Duration
	maxTickets    int
	maxClients    int
	activeClients int
}

// NewStreamHandler 构造 SSE 流处理器。
func NewStreamHandler(r *core.Runner) *StreamHandler {
	return &StreamHandler{
		runner:     r,
		tickets:    make(map[string]time.Time),
		keepalive:  15 * time.Second,
		maxTickets: defaultMaxStreamTickets,
		maxClients: defaultMaxStreamClients,
	}
}

func (h *StreamHandler) maxTicketsLimit() int {
	if h.maxTickets > 0 {
		return h.maxTickets
	}
	return defaultMaxStreamTickets
}

func (h *StreamHandler) maxClientsLimit() int {
	if h.maxClients > 0 {
		return h.maxClients
	}
	return defaultMaxStreamClients
}

// IssueTicket 在 JWT 鉴权下签发一次性 SSE 订阅凭据，避免将长效 JWT 放入 QueryString。
func (h *StreamHandler) IssueTicket(c *gin.Context) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	ticket := hex.EncodeToString(buf)
	now := time.Now()

	h.mu.Lock()
	for k, exp := range h.tickets {
		if !now.Before(exp) {
			delete(h.tickets, k)
		}
	}
	if len(h.tickets) >= h.maxTicketsLimit() {
		h.mu.Unlock()
		errResp(c, http.StatusTooManyRequests, &simpleErr{msg: "too many pending stream tickets"})
		return
	}
	h.tickets[ticket] = now.Add(streamTicketTTL)
	h.mu.Unlock()

	c.JSON(http.StatusOK, gin.H{
		"ticket":    ticket,
		"expiresIn": int(streamTicketTTL.Seconds()),
	})
}

func (h *StreamHandler) consumeTicket(ticket string) bool {
	if ticket == "" {
		return false
	}
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	exp, ok := h.tickets[ticket]
	if !ok {
		return false
	}
	delete(h.tickets, ticket)
	return now.Before(exp)
}

func (h *StreamHandler) acquireClientSlot() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.activeClients >= h.maxClientsLimit() {
		return false
	}
	h.activeClients++
	return true
}

func (h *StreamHandler) releaseClientSlot() {
	h.mu.Lock()
	if h.activeClients > 0 {
		h.activeClients--
	}
	h.mu.Unlock()
}

// StreamValues 校验并消费一次性 ticket 后持续通过 SSE 推送点位实时样本与告警变更。
func (h *StreamHandler) StreamValues(c *gin.Context) {
	ticket := strings.TrimSpace(c.Query("ticket"))
	if !h.consumeTicket(ticket) {
		errResp(c, http.StatusUnauthorized, &simpleErr{msg: "invalid or expired stream ticket"})
		return
	}
	if !h.acquireClientSlot() {
		errResp(c, http.StatusTooManyRequests, &simpleErr{msg: "too many active stream connections"})
		return
	}
	defer h.releaseClientSlot()

	groupFilter := strings.TrimSpace(c.Query("groupId"))

	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	// Server.WriteTimeout 在读完请求头时就定下绝对写截止时间。长连接必须按响应单独续期。
	extendWriteDeadline := func() {
		_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(30 * time.Second))
	}
	extendWriteDeadline()

	writeEvent := func(event, jsonData string) bool {
		if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, jsonData); err != nil {
			return false
		}
		c.Writer.Flush()
		extendWriteDeadline()
		return true
	}

	// 1. 立即发送当前缓存快照。
	if h.runner != nil {
		var snapshot interface{}
		if groupFilter != "" {
			snapshot = map[string]interface{}{
				groupFilter: h.runner.LastValues(groupFilter),
			}
		} else {
			snapshot = h.runner.ValueCache().GetAllLatest()
		}
		if raw, err := json.Marshal(snapshot); err == nil {
			if !writeEvent("snapshot", string(raw)) {
				return
			}
		}
	}

	var (
		dataCh     chan core.Event
		alarmCh    chan core.Event
		unsubData  func()
		unsubAlarm func()
	)
	if h.runner != nil && h.runner.EventBus() != nil {
		bus := h.runner.EventBus()
		dataCh, unsubData = bus.Subscribe("group/data/#", 64)
		alarmCh, unsubAlarm = bus.Subscribe("alarm/#", 32)
	}
	defer func() {
		if unsubData != nil {
			unsubData()
		}
		if unsubAlarm != nil {
			unsubAlarm()
		}
	}()

	kaInterval := h.keepalive
	if kaInterval <= 0 {
		kaInterval = 15 * time.Second
	}
	ticker := time.NewTicker(kaInterval)
	defer ticker.Stop()

	ctx := c.Request.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case evt, ok := <-dataCh:
			if !ok {
				dataCh = nil
				continue
			}
			batch, ok := evt.Payload.(core.SampleBatch)
			if !ok {
				continue
			}
			if groupFilter != "" && batch.GroupID != groupFilter {
				continue
			}
			raw, err := json.Marshal(batch)
			if err != nil {
				continue
			}
			if !writeEvent("sample", string(raw)) {
				return
			}
		case evt, ok := <-alarmCh:
			if !ok {
				alarmCh = nil
				continue
			}
			if evt.Topic == "alarm/trigger" {
				continue
			}
			raw, err := json.Marshal(gin.H{
				"topic":   evt.Topic,
				"payload": evt.Payload,
				"time":    evt.Timestamp,
			})
			if err != nil {
				continue
			}
			if !writeEvent("alarm", string(raw)) {
				return
			}
		case <-ticker.C:
			extendWriteDeadline()
			if _, err := fmt.Fprint(c.Writer, ": keepalive\n\n"); err != nil {
				return
			}
			c.Writer.Flush()
			extendWriteDeadline()
		}
	}
}
