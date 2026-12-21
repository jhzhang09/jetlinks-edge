package handler

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

// Author: jhzhang
// Date: 2026-12-19

// AuditHandler 提供管理操作审计查询。
type AuditHandler struct {
	store *store.Store
}

// NewAuditHandler 创建审计查询处理器。
func NewAuditHandler(st *store.Store) *AuditHandler {
	return &AuditHandler{store: st}
}

// List 返回最近的写操作审计，支持按用户、方法、路径关键词、状态码过滤。
func (h *AuditHandler) List(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	var status int
	if raw := c.Query("status"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			errResp(c, http.StatusBadRequest, fmt.Errorf("invalid status %q", raw))
			return
		}
		status = parsed
	}
	rows, err := h.store.QueryAudits(c.Request.Context(), core.AuditFilter{
		Username: c.Query("username"),
		Method:   c.Query("method"),
		Path:     c.Query("path"),
		Status:   status,
		Limit:    limit,
	})
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": rows})
}

// HistoryHandler 提供采集组本地历史采样查询。
type HistoryHandler struct {
	store *store.Store
}

// NewHistoryHandler 创建历史查询处理器。
func NewHistoryHandler(st *store.Store) *HistoryHandler {
	return &HistoryHandler{store: st}
}

// ListByGroup 返回一个采集组的最近采样。历史未开启时结果为空。
func (h *HistoryHandler) ListByGroup(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	var since time.Time
	if raw := c.Query("since"); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			errResp(c, http.StatusBadRequest, err)
			return
		}
		since = parsed
	}
	rows, err := h.store.ListHistory(c.Request.Context(), c.Param("id"), since, limit)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": rows})
}
