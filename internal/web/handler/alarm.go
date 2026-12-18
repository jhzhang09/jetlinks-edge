package handler

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

// AlarmHandler 提供持久化告警历史的查询、确认和解决接口。
type AlarmHandler struct {
	manager *core.AlarmManager
	store   core.AlarmStore
}

// NewAlarmHandler 构造告警处理器。
func NewAlarmHandler(manager *core.AlarmManager, st core.AlarmStore) *AlarmHandler {
	return &AlarmHandler{manager: manager, store: st}
}

// List 查询告警历史，支持 ?status=&severity=&sourceType=&limit=&offset=。
func (h *AlarmHandler) List(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	offset, _ := strconv.Atoi(c.Query("offset"))
	filter := core.AlarmFilter{
		Status:     strings.TrimSpace(c.Query("status")),
		Severity:   strings.TrimSpace(c.Query("severity")),
		SourceType: strings.TrimSpace(c.Query("sourceType")),
		Limit:      limit,
		Offset:     offset,
	}
	var (
		items []core.AlarmRecord
		total int64
		err   error
	)
	if h.manager != nil {
		items, total, err = h.manager.List(c.Request.Context(), filter)
	} else if h.store != nil {
		items, total, err = h.store.ListAlarms(c.Request.Context(), filter)
	}
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if items == nil {
		items = []core.AlarmRecord{}
	}
	c.JSON(http.StatusOK, gin.H{
		"items": items,
		"total": total,
	})
}

// Ack 确认告警。
func (h *AlarmHandler) Ack(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	username := "admin"
	if u := strings.TrimSpace(c.GetString("username")); u != "" {
		username = u
	}
	var (
		rec *core.AlarmRecord
		err error
	)
	if h.manager != nil {
		rec, err = h.manager.Ack(c.Request.Context(), id, username)
	} else if h.store != nil {
		rec, err = h.store.AckAlarm(c.Request.Context(), id, username)
	}
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if rec == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	c.JSON(http.StatusOK, rec)
}

// Resolve 解决告警。
func (h *AlarmHandler) Resolve(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	var (
		rec *core.AlarmRecord
		err error
	)
	if h.manager != nil {
		rec, err = h.manager.Resolve(c.Request.Context(), id)
	} else if h.store != nil {
		rec, err = h.store.ResolveAlarm(c.Request.Context(), id)
	}
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if rec == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	c.JSON(http.StatusOK, rec)
}
