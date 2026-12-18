package core

import (
	"encoding/hex"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const defaultPacketTraceSize = 256

// PacketFrame 表示一条南向原始协议报文抓包记录。
type PacketFrame struct {
	ID           uint64    `json:"id"`
	Timestamp    time.Time `json:"timestamp"`
	ConnectionID string    `json:"connectionId"`
	Direction    string    `json:"direction"` // tx / rx
	Hex          string    `json:"hex"`
	Len          int       `json:"len"`
	Note         string    `json:"note,omitempty"`
}

// PacketTracerHub 管理各个南向物理连接的原始报文抓包开关与有界环形缓冲。
type PacketTracerHub struct {
	capacity int
	seq      atomic.Uint64

	mu      sync.RWMutex
	enabled map[string]bool
	frames  map[string][]PacketFrame
}

// NewPacketTracerHub 创建抓包中心，capacity <= 0 时使用默认缓冲上限 256 条。
func NewPacketTracerHub(capacity int) *PacketTracerHub {
	if capacity <= 0 {
		capacity = defaultPacketTraceSize
	}
	return &PacketTracerHub{
		capacity: capacity,
		enabled:  map[string]bool{},
		frames:   map[string][]PacketFrame{},
	}
}

// Capacity 返回单连接保留的最大抓包帧数。
func (h *PacketTracerHub) Capacity() int {
	return h.capacity
}

// SetEnabled 开启或关闭指定物理连接的抓包。
func (h *PacketTracerHub) SetEnabled(connID string, enabled bool) {
	h.mu.Lock()
	if enabled {
		h.enabled[connID] = true
	} else {
		delete(h.enabled, connID)
	}
	h.mu.Unlock()
}

// IsEnabled 返回指定物理连接当前是否处于抓包状态。
func (h *PacketTracerHub) IsEnabled(connID string) bool {
	h.mu.RLock()
	on := h.enabled[connID]
	h.mu.RUnlock()
	return on
}

// Record 在连接已开启抓包时记录一条收发报文。
func (h *PacketTracerHub) Record(connID, direction string, frame []byte, note string) {
	h.mu.RLock()
	on := h.enabled[connID]
	h.mu.RUnlock()
	if !on {
		return
	}
	dir := strings.ToLower(strings.TrimSpace(direction))
	if dir == "" {
		dir = "rx"
	}
	rec := PacketFrame{
		ID:           h.seq.Add(1),
		Timestamp:    time.Now(),
		ConnectionID: connID,
		Direction:    dir,
		Hex:          formatHexBytes(frame),
		Len:          len(frame),
		Note:         note,
	}

	h.mu.Lock()
	if !h.enabled[connID] {
		h.mu.Unlock()
		return
	}
	buf := append(h.frames[connID], rec)
	if len(buf) > h.capacity {
		trim := len(buf) - h.capacity
		copied := make([]PacketFrame, h.capacity)
		copy(copied, buf[trim:])
		buf = copied
	}
	h.frames[connID] = buf
	h.mu.Unlock()
}

// List 返回指定连接的抓包记录副本（按时间从旧到新排序）。
func (h *PacketTracerHub) List(connID string) []PacketFrame {
	h.mu.RLock()
	defer h.mu.RUnlock()
	buf := h.frames[connID]
	if len(buf) == 0 {
		return []PacketFrame{}
	}
	out := make([]PacketFrame, len(buf))
	copy(out, buf)
	return out
}

// Clear 清空指定连接的抓包缓存。
func (h *PacketTracerHub) Clear(connID string) {
	h.mu.Lock()
	delete(h.frames, connID)
	h.mu.Unlock()
}

func formatHexBytes(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	encoded := strings.ToUpper(hex.EncodeToString(data))
	var b strings.Builder
	b.Grow(len(encoded) + len(encoded)/2)
	for i := 0; i < len(encoded); i += 2 {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(encoded[i : i+2])
	}
	return b.String()
}
