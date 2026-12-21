package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

// TagHandler 点位管理。
type TagHandler struct {
	runner *core.Runner
	store  *store.Store
}

// NewTagHandler 构造器。
func NewTagHandler(r *core.Runner, s *store.Store) *TagHandler {
	return &TagHandler{runner: r, store: s}
}

// ListByGroup 列出某个采集组的所有点位。
func (h *TagHandler) ListByGroup(c *gin.Context) {
	groupID := c.Param("id")
	tags, err := h.store.ListTagsByGroup(c.Request.Context(), groupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": tags})
}

// Create 新建点位。
func (h *TagHandler) Create(c *gin.Context) {
	groupID := c.Param("id")
	var t core.Tag
	if err := c.ShouldBindJSON(&t); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(t.Name) == "" {
		errResp(c, http.StatusBadRequest, errMissingField("name"))
		return
	}
	t.Name = strings.TrimSpace(t.Name)
	if t.ID == "" {
		t.ID = uuid.NewString()
	}
	if t.WriteMin != nil && t.WriteMax != nil && *t.WriteMin > *t.WriteMax {
		errResp(c, http.StatusBadRequest, errors.New("writeMin cannot be greater than writeMax"))
		return
	}
	t.GroupID = groupID
	if t.Access == "" {
		t.Access = core.AccessRO
	}
	t.SyncLegacyToConfig()
	group, err := h.store.GetGroup(c.Request.Context(), groupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if group == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	config, err := h.runner.DefaultTagConfig(group.Driver, t.Config)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	t.Config = config
	if err := h.runner.ValidateTagConfig(group.Driver, t.Config); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.validateTagWithDriver(c.Request.Context(), group, t); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.store.SaveTag(c.Request.Context(), &t); err != nil {
		if errors.Is(err, store.ErrDuplicateTagName) {
			errResp(c, http.StatusConflict, err)
			return
		}
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.runner.Reload(c.Request.Context(), groupID); err != nil {
		rollbackErr := h.store.DeleteTag(c.Request.Context(), t.ID)
		if rollbackErr == nil {
			rollbackErr = h.runner.Reload(c.Request.Context(), groupID)
		}
		if rollbackErr != nil {
			err = fmt.Errorf("apply tag creation: %w; rollback failed: %v", err, rollbackErr)
		}
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, t)
}

func (h *TagHandler) validateTagWithDriver(ctx context.Context, group *core.Group, t core.Tag) error {
	if group == nil || group.ConnectionID == "" {
		return nil
	}
	conn, err := h.store.GetConnection(ctx, group.ConnectionID)
	if err != nil || conn == nil {
		return err
	}
	return h.runner.ValidateTagForConnection(ctx, conn, t)
}

// Update 更新点位。
func (h *TagHandler) Update(c *gin.Context) {
	id := c.Param("id")
	var t core.Tag
	if err := c.ShouldBindJSON(&t); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(t.Name) == "" {
		errResp(c, http.StatusBadRequest, errMissingField("name"))
		return
	}
	t.Name = strings.TrimSpace(t.Name)
	t.ID = id
	if t.WriteMin != nil && t.WriteMax != nil && *t.WriteMin > *t.WriteMax {
		errResp(c, http.StatusBadRequest, errors.New("writeMin cannot be greater than writeMax"))
		return
	}
	t.SyncLegacyToConfig()
	existing, err := h.store.GetTag(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if existing == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	t.GroupID = existing.GroupID
	group, err := h.store.GetGroup(c.Request.Context(), t.GroupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if group == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	config, err := h.runner.DefaultTagConfig(group.Driver, t.Config)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	t.Config = config
	if err := h.runner.ValidateTagConfig(group.Driver, t.Config); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.validateTagWithDriver(c.Request.Context(), group, t); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.store.SaveTag(c.Request.Context(), &t); err != nil {
		if errors.Is(err, store.ErrDuplicateTagName) {
			errResp(c, http.StatusConflict, err)
			return
		}
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.runner.Reload(c.Request.Context(), t.GroupID); err != nil {
		rollbackErr := h.store.SaveTag(c.Request.Context(), existing)
		if rollbackErr == nil {
			rollbackErr = h.runner.Reload(c.Request.Context(), t.GroupID)
		}
		if rollbackErr != nil {
			err = fmt.Errorf("apply tag update: %w; rollback failed: %v", err, rollbackErr)
		}
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, t)
}

// Delete 删除点位。
func (h *TagHandler) Delete(c *gin.Context) {
	id := c.Param("id")
	tag, err := h.store.GetTag(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if tag == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	if err := h.store.DeleteTag(c.Request.Context(), id); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.runner.Reload(c.Request.Context(), tag.GroupID); err != nil {
		rollbackErr := h.store.SaveTag(c.Request.Context(), tag)
		if rollbackErr == nil {
			rollbackErr = h.runner.Reload(c.Request.Context(), tag.GroupID)
		}
		if rollbackErr != nil {
			err = fmt.Errorf("apply tag deletion: %w; rollback failed: %v", err, rollbackErr)
		}
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": id})
}

// Read 主动读点位。
func (h *TagHandler) Read(c *gin.Context) {
	id := c.Param("id")
	tag, err := h.store.GetTag(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if tag == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	v, err := h.runner.ReadTag(ctx, tag.GroupID, id)
	if err != nil {
		v.Quality = core.QualityBad
		v.Error = err.Error()
	}
	c.JSON(http.StatusOK, v)
}

// Write 主动写点位（支持可选 readBack 立即回读与 pulseMs 脉冲复位）。
func (h *TagHandler) Write(c *gin.Context) {
	id := c.Param("id")
	var req struct {
		Value      interface{} `json:"value"`
		ReadBack   *bool       `json:"readBack"`
		PulseMs    int         `json:"pulseMs"`
		PulseReset interface{} `json:"pulseReset"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if req.PulseMs < 0 || (req.PulseMs > 0 && (req.PulseMs < core.MinPulseDurationMs || req.PulseMs > core.MaxPulseDurationMs)) {
		errResp(c, http.StatusBadRequest, fmt.Errorf("%w: pulseMs must be 0 or within [%d, %d]", core.ErrInvalidWriteOptions, core.MinPulseDurationMs, core.MaxPulseDurationMs))
		return
	}
	tag, err := h.store.GetTag(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if tag == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}

	readBack := true
	if req.ReadBack != nil {
		readBack = *req.ReadBack
	}
	timeout := 5 * time.Second
	if req.PulseMs > 0 {
		timeout = time.Duration(req.PulseMs)*time.Millisecond + 10*time.Second
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
	defer cancel()

	res, err := h.runner.WriteTagWithOptions(ctx, tag.GroupID, id, req.Value, core.WriteOptions{
		ReadBack:   readBack,
		PulseMs:    req.PulseMs,
		PulseReset: req.PulseReset,
	})
	if err != nil {
		switch {
		case errors.Is(err, core.ErrTagReadOnly):
			errResp(c, http.StatusForbidden, err)
		case errors.Is(err, core.ErrWriteOutOfRange), errors.Is(err, core.ErrInvalidWriteOptions):
			errResp(c, http.StatusBadRequest, err)
		default:
			errResp(c, http.StatusInternalServerError, err)
		}
		return
	}
	resp := gin.H{
		"id":      id,
		"written": res.Written,
		"value":   res.Value,
	}
	if res.PulseMs > 0 {
		resp["pulseMs"] = res.PulseMs
		resp["resetValue"] = res.ResetValue
	}
	if res.ReadBack != nil {
		resp["readBack"] = res.ReadBack
	}
	if res.ReadBackErr != "" {
		resp["readBackError"] = res.ReadBackErr
	}
	c.JSON(http.StatusOK, resp)
}

// LastValues 返回采集组最近一次采集值。
func (h *TagHandler) LastValues(c *gin.Context) {
	id := c.Param("id")
	c.JSON(http.StatusOK, h.runner.LastValues(id))
}
