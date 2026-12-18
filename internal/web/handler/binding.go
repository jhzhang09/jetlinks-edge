package handler

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

// BindingHandler 管理采集组与北向应用的绑定关系及其每绑定私有配置。
type BindingHandler struct {
	runner *core.Runner
	store  *store.Store
}

// NewBindingHandler 构造绑定管理器。
func NewBindingHandler(r *core.Runner, s *store.Store) *BindingHandler {
	return &BindingHandler{runner: r, store: s}
}

// List 查询绑定列表（支持 ?groupId=&northAppId= 过滤）。
func (h *BindingHandler) List(c *gin.Context) {
	groupID := strings.TrimSpace(c.Query("groupId"))
	northAppID := strings.TrimSpace(c.Query("northAppId"))
	items, err := h.store.ListBindings(c.Request.Context(), groupID, northAppID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if items == nil {
		items = []core.GroupNorthAppBinding{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// Create 新增或覆盖采集组与北向应用绑定。
func (h *BindingHandler) Create(c *gin.Context) {
	var req core.GroupNorthAppBinding
	if err := c.ShouldBindJSON(&req); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	req.GroupID = strings.TrimSpace(req.GroupID)
	req.NorthAppID = strings.TrimSpace(req.NorthAppID)
	if req.GroupID == "" {
		errResp(c, http.StatusBadRequest, errMissingField("groupId"))
		return
	}
	if req.NorthAppID == "" {
		errResp(c, http.StatusBadRequest, errMissingField("northAppId"))
		return
	}

	group, err := h.store.GetGroup(c.Request.Context(), req.GroupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if group == nil {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: fmt.Sprintf("group not found: %s", req.GroupID)})
		return
	}
	app, err := h.store.GetNorthApp(c.Request.Context(), req.NorthAppID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if app == nil {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: fmt.Sprintf("north app not found: %s", req.NorthAppID)})
		return
	}

	candidate := cloneBindingConfigMap(req.Config)
	if _, ok := candidate["productId"]; !ok && group.Device.ProductID != "" {
		candidate["productId"] = group.Device.ProductID
	}
	if _, ok := candidate["deviceId"]; !ok && group.Device.DeviceID != "" {
		candidate["deviceId"] = group.Device.DeviceID
	}
	if err := h.runner.ValidateNorthBindingConfig(app.Type, candidate); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	defaulted, err := h.runner.DefaultNorthBindingConfig(app.Type, req.Config)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	req.Config = defaulted

	existing, err := h.store.GetBinding(c.Request.Context(), req.GroupID, req.NorthAppID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.store.SaveBinding(c.Request.Context(), &req); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.runner.Reload(c.Request.Context(), req.GroupID); err != nil {
		if existing != nil {
			_ = h.store.SaveBinding(c.Request.Context(), existing)
		} else {
			_ = h.store.DeleteBinding(c.Request.Context(), req.GroupID, req.NorthAppID)
		}
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, req)
}

// Update 更新指定采集组与北向应用的绑定配置。
func (h *BindingHandler) Update(c *gin.Context) {
	groupID := strings.TrimSpace(c.Param("groupId"))
	northAppID := strings.TrimSpace(c.Param("northAppId"))
	existing, err := h.store.GetBinding(c.Request.Context(), groupID, northAppID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if existing == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}

	var body struct {
		Config map[string]interface{} `json:"config"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	group, err := h.store.GetGroup(c.Request.Context(), groupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if group == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	app, err := h.store.GetNorthApp(c.Request.Context(), northAppID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if app == nil {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: fmt.Sprintf("north app not found: %s", northAppID)})
		return
	}

	candidate := cloneBindingConfigMap(body.Config)
	if _, ok := candidate["productId"]; !ok && group.Device.ProductID != "" {
		candidate["productId"] = group.Device.ProductID
	}
	if _, ok := candidate["deviceId"]; !ok && group.Device.DeviceID != "" {
		candidate["deviceId"] = group.Device.DeviceID
	}
	if err := h.runner.ValidateNorthBindingConfig(app.Type, candidate); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	defaulted, err := h.runner.DefaultNorthBindingConfig(app.Type, body.Config)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}

	updated := &core.GroupNorthAppBinding{
		GroupID:    groupID,
		NorthAppID: northAppID,
		Config:     defaulted,
		CreatedAt:  existing.CreatedAt,
	}
	if err := h.store.SaveBinding(c.Request.Context(), updated); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.runner.Reload(c.Request.Context(), groupID); err != nil {
		_ = h.store.SaveBinding(c.Request.Context(), existing)
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}

// Delete 删除指定的采集组与北向应用绑定。
func (h *BindingHandler) Delete(c *gin.Context) {
	groupID := strings.TrimSpace(c.Param("groupId"))
	northAppID := strings.TrimSpace(c.Param("northAppId"))
	if err := h.store.DeleteBinding(c.Request.Context(), groupID, northAppID); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.runner.Reload(c.Request.Context(), groupID); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"groupId": groupID, "northAppId": northAppID, "deleted": true})
}
