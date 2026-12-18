package handler

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

// GroupHandler 采集组管理。
type GroupHandler struct {
	runner *core.Runner
	store  *store.Store
}

// NewGroupHandler 构造器。
func NewGroupHandler(r *core.Runner, s *store.Store) *GroupHandler {
	return &GroupHandler{runner: r, store: s}
}

// List 列出所有采集组。
func (h *GroupHandler) List(c *gin.Context) {
	gs, err := h.store.ListGroups(c.Request.Context())
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	for _, group := range gs {
		redactGroupSecrets(group)
	}
	c.JSON(http.StatusOK, gin.H{"items": gs})
}

// Get 采集组详情。
func (h *GroupHandler) Get(c *gin.Context) {
	id := c.Param("id")
	g, err := h.store.GetGroup(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if g == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	redactGroupSecrets(g)
	c.JSON(http.StatusOK, g)
}

// Create 新建采集组。
func (h *GroupHandler) Create(c *gin.Context) {
	var g core.Group
	if err := c.ShouldBindJSON(&g); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if g.ID == "" {
		g.ID = uuid.NewString()
	}
	existing, err := h.store.GetGroup(c.Request.Context(), g.ID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if existing != nil {
		errResp(c, http.StatusConflict, &simpleErr{msg: "group id already exists"})
		return
	}
	if g.Mode == "" {
		g.Mode = core.GroupModePoll
	}
	if g.Mode != core.GroupModePoll && g.Mode != core.GroupModeSubscribe {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "mode must be 'poll' or 'subscribe'"})
		return
	}
	if g.IntervalMs == 0 {
		g.IntervalMs = 1000
	}
	if g.IntervalMs < 50 {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "intervalMs must be at least 50"})
		return
	}
	if g.ConnectionID == "" {
		errResp(c, http.StatusBadRequest, errMissingField("connectionId"))
		return
	}
	conn, err := h.store.GetConnection(c.Request.Context(), g.ConnectionID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if conn == nil {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "connection not found"})
		return
	}
	config, err := h.runner.DefaultGroupConfig(conn.Driver, g.Config)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	g.Config = config
	if err := h.runner.ValidateGroupConfig(conn.Driver, g.Config); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.validateNorthBindings(c.Request.Context(), &g, nil); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.store.CreateGroup(c.Request.Context(), &g); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	// 若所属连接处于启用状态，立即加载运行；连接被禁用时允许先保存配置。
	if g.Enabled && conn.Enabled {
		if err := h.runner.Reload(c.Request.Context(), g.ID); err != nil {
			_ = h.store.DeleteGroup(c.Request.Context(), g.ID)
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}
	if err := h.store.PopulateGroupDriver(&g); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	redactGroupSecrets(&g)
	c.JSON(http.StatusOK, g)
}

// Update 更新采集组。
func (h *GroupHandler) Update(c *gin.Context) {
	id := c.Param("id")
	existing, err := h.store.GetGroup(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if existing == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	var g core.Group
	if err := c.ShouldBindJSON(&g); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	g.ID = id
	if g.Mode == "" {
		g.Mode = existing.Mode
	}
	if g.Mode == "" {
		g.Mode = core.GroupModePoll
	}
	if g.Mode != core.GroupModePoll && g.Mode != core.GroupModeSubscribe {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "mode must be 'poll' or 'subscribe'"})
		return
	}
	if g.IntervalMs == 0 {
		g.IntervalMs = 1000
	}
	if g.IntervalMs < 50 {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "intervalMs must be at least 50"})
		return
	}
	if g.Device.SecureKey == core.MaskedSecret {
		g.Device.SecureKey = existing.Device.SecureKey
	}
	if g.ConnectionID == "" {
		errResp(c, http.StatusBadRequest, errMissingField("connectionId"))
		return
	}
	conn, err := h.store.GetConnection(c.Request.Context(), g.ConnectionID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if conn == nil {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "connection not found"})
		return
	}
	config, err := h.runner.DefaultGroupConfig(conn.Driver, g.Config)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	g.Config = config
	if err := h.runner.ValidateGroupConfig(conn.Driver, g.Config); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.validateNorthBindings(c.Request.Context(), &g, existing); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.store.SaveGroup(c.Request.Context(), &g); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	// 仅在禁用组或连接已启用时热重载运行时；若连接禁用则保持已保存配置待命。
	if !g.Enabled || conn.Enabled {
		if err := h.runner.Reload(c.Request.Context(), id); err != nil {
			rollbackErr := h.store.SaveGroup(c.Request.Context(), existing)
			if rollbackErr == nil {
				rollbackErr = h.runner.Reload(c.Request.Context(), id)
			}
			if rollbackErr != nil {
				err = fmt.Errorf("apply group update: %w; rollback failed: %v", err, rollbackErr)
			}
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}
	if err := h.store.PopulateGroupDriver(&g); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	redactGroupSecrets(&g)
	c.JSON(http.StatusOK, g)
}

// Delete 删除采集组。
func (h *GroupHandler) Delete(c *gin.Context) {
	id := c.Param("id")
	if err := h.store.DeleteGroup(c.Request.Context(), id); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.runner.Reload(c.Request.Context(), id); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": id})
}

// Reload 手动触发采集组热重启。
func (h *GroupHandler) Reload(c *gin.Context) {
	id := c.Param("id")
	if err := h.runner.Reload(c.Request.Context(), id); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": id, "reloaded": true})
}

// BrowseOPCUA 浏览指定的 OPC UA 节点。
func (h *GroupHandler) BrowseOPCUA(c *gin.Context) {
	id := c.Param("id")
	nodeId := c.Query("nodeId")
	nodes, err := h.runner.BrowseOPCUA(c.Request.Context(), id, nodeId)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": nodes})
}

var errNotFound = &simpleErr{msg: "not found"}

type simpleErr struct{ msg string }

func (e *simpleErr) Error() string { return e.msg }

func redactGroupSecrets(group *core.Group) {
	if group != nil && group.Device.SecureKey != "" {
		group.Device.SecureKey = core.MaskedSecret
	}
}

func (h *GroupHandler) validateNorthBindings(ctx context.Context, g *core.Group, existing *core.Group) error {
	if g == nil {
		return nil
	}
	appIDs := collectBindingAppIDs(g.NorthAppID, g.Bindings)
	if len(appIDs) == 0 {
		g.NorthAppID = ""
		g.Bindings = nil
		return nil
	}
	g.NorthAppID = strings.Join(appIDs, ",")

	existingByApp := make(map[string]map[string]interface{})
	if existing != nil {
		for _, eb := range existing.Bindings {
			existingByApp[eb.NorthAppID] = eb.Config
		}
	}
	providedByApp := make(map[string]map[string]interface{}, len(g.Bindings))
	for _, b := range g.Bindings {
		if id := strings.TrimSpace(b.NorthAppID); id != "" && b.Config != nil {
			providedByApp[id] = b.Config
		}
	}

	normalized := make([]core.GroupNorthAppBinding, 0, len(appIDs))
	for _, appID := range appIDs {
		app, err := h.store.GetNorthApp(ctx, appID)
		if err != nil {
			return err
		}
		if app == nil {
			return fmt.Errorf("north app not found: %s", appID)
		}
		rawCfg := providedByApp[appID]
		if rawCfg == nil {
			rawCfg = existingByApp[appID]
		}
		candidate := cloneBindingConfigMap(rawCfg)
		// 对兼容旧 API 只填了 group.device 的场景回退补齐子设备身份后再按 BindingSchema 校验。
		if _, ok := candidate["productId"]; !ok && g.Device.ProductID != "" {
			candidate["productId"] = g.Device.ProductID
		}
		if _, ok := candidate["deviceId"]; !ok && g.Device.DeviceID != "" {
			candidate["deviceId"] = g.Device.DeviceID
		}
		if err := h.runner.ValidateNorthBindingConfig(app.Type, candidate); err != nil {
			return fmt.Errorf("binding %s (%s): %w", appID, app.Type, err)
		}
		defaulted, err := h.runner.DefaultNorthBindingConfig(app.Type, rawCfg)
		if err != nil {
			return err
		}
		normalized = append(normalized, core.GroupNorthAppBinding{
			GroupID:    g.ID,
			NorthAppID: appID,
			Config:     defaulted,
		})
	}
	g.Bindings = normalized
	return nil
}

func collectBindingAppIDs(northAppIDs string, bindings []core.GroupNorthAppBinding) []string {
	seen := make(map[string]struct{})
	var out []string
	if strings.TrimSpace(northAppIDs) != "" {
		for _, part := range strings.Split(northAppIDs, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if _, ok := seen[part]; ok {
				continue
			}
			seen[part] = struct{}{}
			out = append(out, part)
		}
		return out
	}
	for _, b := range bindings {
		id := strings.TrimSpace(b.NorthAppID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func cloneBindingConfigMap(src map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}
