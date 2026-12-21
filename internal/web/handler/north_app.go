package handler

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

// NorthAppHandler 北向应用管理。
type NorthAppHandler struct {
	runner *core.Runner
}

// NewNorthAppHandler 构造器。
func NewNorthAppHandler(r *core.Runner) *NorthAppHandler {
	return &NorthAppHandler{runner: r}
}

// List 列出所有北向应用 + 状态。
func (h *NorthAppHandler) List(c *gin.Context) {
	items, err := h.runner.ListNorthAppStatus(c.Request.Context())
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"items": items,
		"types": h.runner.NorthApps(), // 注册表里可用的类型
	})
}

// Get 详情。
func (h *NorthAppHandler) Get(c *gin.Context) {
	id := c.Param("id")
	n, err := h.runner.Store().GetNorthApp(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if n == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	if err := h.redactConfig(n); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, n)
}

// Create 新建。
func (h *NorthAppHandler) Create(c *gin.Context) {
	var n core.NorthApp
	if err := c.ShouldBindJSON(&n); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if n.ID == "" {
		n.ID = uuid.NewString()
	}
	existing, err := h.runner.Store().GetNorthApp(c.Request.Context(), n.ID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if existing != nil {
		errResp(c, http.StatusConflict, &simpleErr{msg: "north app id already exists"})
		return
	}
	if n.Name == "" || n.Type == "" {
		errResp(c, http.StatusBadRequest, errMissingField("name/type"))
		return
	}
	config, err := h.runner.DefaultNorthConfig(n.Type, n.Config)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	n.Config = config
	if err := h.runner.ValidateNorthConfig(n.Type, n.Config); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.runner.Store().CreateNorthApp(c.Request.Context(), &n); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if n.Enabled {
		if err := h.runner.ReloadNorthApp(c.Request.Context(), n.ID); err != nil {
			_ = h.runner.Store().DeleteNorthApp(c.Request.Context(), n.ID)
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}
	if err := h.redactConfig(&n); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, n)
}

// Update 更新。
func (h *NorthAppHandler) Update(c *gin.Context) {
	id := c.Param("id")
	existing, err := h.runner.Store().GetNorthApp(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if existing == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	var n core.NorthApp
	if err := c.ShouldBindJSON(&n); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	n.ID = id
	n.CreatedAt = existing.CreatedAt
	if n.Name == "" || n.Type == "" {
		errResp(c, http.StatusBadRequest, errMissingField("name/type"))
		return
	}
	merged := n.Config
	if n.Type == existing.Type {
		merged, err = h.runner.MergeNorthSensitiveConfig(n.Type, n.Config, existing.Config)
		if err != nil {
			errResp(c, http.StatusBadRequest, err)
			return
		}
	}
	config, err := h.runner.DefaultNorthConfig(n.Type, merged)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	n.Config = config
	if err := h.runner.ValidateNorthConfig(n.Type, n.Config); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.runner.Store().SaveNorthApp(c.Request.Context(), &n); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	// 重建实例（已存在的 Group 会自动引用新实例）
	if err := h.runner.ReloadNorthApp(c.Request.Context(), id); err != nil {
		rollbackErr := h.runner.Store().SaveNorthApp(c.Request.Context(), existing)
		if rollbackErr == nil {
			rollbackErr = h.runner.ReloadNorthApp(c.Request.Context(), id)
		}
		if rollbackErr != nil {
			err = fmt.Errorf("apply north app update: %w; rollback failed: %v", err, rollbackErr)
		}
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.redactConfig(&n); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, n)
}

// redactConfig 对北向应用响应配置中的敏感字段进行脱敏。
// 持久化和运行时实例已在调用前完成配置复制，因此这里只修改响应对象，
// 不会把脱敏占位符写回数据库或传递给正在运行的插件。
func (h *NorthAppHandler) redactConfig(n *core.NorthApp) error {
	redacted, err := h.runner.RedactNorthConfig(n.Type, n.Config)
	if err != nil {
		n.Config = core.RedactUnknownConfig(n.Config)
		return nil
	}
	n.Config = redacted
	return nil
}

// Delete 删除（会解除所有 Group 的绑定）。
func (h *NorthAppHandler) Delete(c *gin.Context) {
	id := c.Param("id")
	if err := h.runner.Store().DeleteNorthApp(c.Request.Context(), id); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.runner.ReloadNorthApp(c.Request.Context(), id); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": id})
}

// Reload 手动重启北向应用实例。
func (h *NorthAppHandler) Reload(c *gin.Context) {
	id := c.Param("id")
	if err := h.runner.ReloadNorthApp(c.Request.Context(), id); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": id, "reloaded": true})
}

// InspectQueue 返回北向应用的内存与磁盘队列状态及待发消息预览。
func (h *NorthAppHandler) InspectQueue(c *gin.Context) {
	id := c.Param("id")
	limit, _ := strconv.Atoi(c.Query("limit"))
	snap, err := h.runner.InspectNorthAppQueue(c.Request.Context(), id, limit)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if snap == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	c.JSON(http.StatusOK, snap)
}

// FlushQueue 触发运行中北向应用立即尝试补发重放磁盘队列中的积压消息。
func (h *NorthAppHandler) FlushQueue(c *gin.Context) {
	id := c.Param("id")
	res, err := h.runner.FlushNorthAppQueue(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if res == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	c.JSON(http.StatusOK, res)
}

// ClearQueue 清空指定北向应用的持久化磁盘队列。
func (h *NorthAppHandler) ClearQueue(c *gin.Context) {
	id := c.Param("id")
	cleared, exists, err := h.runner.ClearNorthAppQueue(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if !exists {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": id, "cleared": cleared})
}
