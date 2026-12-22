package handler

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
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

// HistoryHandler 提供采集组本地历史采样查询与导出。
type HistoryHandler struct {
	store *store.Store
}

// NewHistoryHandler 创建历史查询处理器。
func NewHistoryHandler(st *store.Store) *HistoryHandler {
	return &HistoryHandler{store: st}
}

func parseHistoryFilter(c *gin.Context, defaultLimit int) (core.HistoryFilter, error) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 {
		limit = defaultLimit
	}
	fromRaw := strings.TrimSpace(c.Query("from"))
	if fromRaw == "" {
		fromRaw = strings.TrimSpace(c.Query("since"))
	}
	var from, to time.Time
	if fromRaw != "" {
		parsed, err := time.Parse(time.RFC3339, fromRaw)
		if err != nil {
			return core.HistoryFilter{}, fmt.Errorf("invalid from/since time: %w", err)
		}
		from = parsed
	}
	if toRaw := strings.TrimSpace(c.Query("to")); toRaw != "" {
		parsed, err := time.Parse(time.RFC3339, toRaw)
		if err != nil {
			return core.HistoryFilter{}, fmt.Errorf("invalid to time: %w", err)
		}
		to = parsed
	}
	return core.HistoryFilter{
		GroupID: c.Param("id"),
		TagID:   c.Query("tagId"),
		TagName: c.Query("tagName"),
		Quality: c.Query("quality"),
		From:    from,
		To:      to,
		Limit:   limit,
	}, nil
}

// ListByGroup 返回一个采集组的最近采样，支持按 tagId/tagName/quality/from/to/limit 过滤。
func (h *HistoryHandler) ListByGroup(c *gin.Context) {
	filter, err := parseHistoryFilter(c, 200)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	rows, err := h.store.QueryHistory(c.Request.Context(), filter)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": rows})
}

// ExportByGroup 导出一个采集组的本地历史采样（支持 format=csv|json）。
func (h *HistoryHandler) ExportByGroup(c *gin.Context) {
	extendRequestWriteDeadline(c, largeTransferTimeout)
	filter, err := parseHistoryFilter(c, 2000)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	rows, err := h.store.QueryHistory(c.Request.Context(), filter)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}

	format := strings.ToLower(strings.TrimSpace(c.Query("format")))
	if format == "" {
		format = "csv"
	}
	safeGroupID := sanitizeDownloadName(filter.GroupID)
	switch format {
	case "json":
		c.Header("Content-Type", "application/json; charset=utf-8")
		c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="history-%s.json"`, safeGroupID))
		c.JSON(http.StatusOK, gin.H{"items": rows})
	case "csv":
		c.Header("Content-Type", "text/csv; charset=utf-8")
		c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="history-%s.csv"`, safeGroupID))
		w := csv.NewWriter(c.Writer)
		_ = w.Write([]string{"sampledAt", "tagId", "name", "value", "quality", "error"})
		for _, row := range rows {
			valStr := row.ValueJSON
			if row.Value != nil {
				if b, mErr := json.Marshal(row.Value); mErr == nil {
					valStr = string(b)
				}
			}
			_ = w.Write([]string{
				row.SampledAt.UTC().Format(time.RFC3339Nano),
				row.TagID,
				row.Name,
				valStr,
				row.Quality,
				row.Error,
			})
		}
		w.Flush()
	default:
		errResp(c, http.StatusBadRequest, fmt.Errorf("unsupported format %q (expected csv or json)", format))
	}
}

func sanitizeDownloadName(raw string) string {
	var b strings.Builder
	for _, ch := range raw {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			b.WriteRune(ch)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "group"
	}
	return b.String()
}
