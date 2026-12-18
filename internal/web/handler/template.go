package handler

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

// TemplateHandler 管理设备模板 CRUD、按模板实例化采集组以及从采集组另存模板。
type TemplateHandler struct {
	runner *core.Runner
	store  *store.Store
}

// NewTemplateHandler 构造设备模板处理器。
func NewTemplateHandler(r *core.Runner, s *store.Store) *TemplateHandler {
	return &TemplateHandler{runner: r, store: s}
}

// List 列出所有设备模板。
func (h *TemplateHandler) List(c *gin.Context) {
	items, err := h.store.ListTemplates(c.Request.Context())
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if items == nil {
		items = []*core.DeviceTemplate{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// Get 获取单个设备模板详情。
func (h *TemplateHandler) Get(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	tpl, err := h.store.GetTemplate(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if tpl == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	c.JSON(http.StatusOK, tpl)
}

// Create 新建设备模板。
func (h *TemplateHandler) Create(c *gin.Context) {
	var tpl core.DeviceTemplate
	if err := c.ShouldBindJSON(&tpl); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.validateAndNormalizeTemplate(&tpl); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if tpl.ID == "" {
		tpl.ID = uuid.NewString()
	}
	if existing, err := h.store.GetTemplate(c.Request.Context(), tpl.ID); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	} else if existing != nil {
		errResp(c, http.StatusConflict, &simpleErr{msg: "template id already exists"})
		return
	}
	if err := h.store.SaveTemplate(c.Request.Context(), &tpl); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, tpl)
}

// Update 更新已有设备模板。
func (h *TemplateHandler) Update(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	existing, err := h.store.GetTemplate(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if existing == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	var tpl core.DeviceTemplate
	if err := c.ShouldBindJSON(&tpl); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	tpl.ID = id
	tpl.CreatedAt = existing.CreatedAt
	if err := h.validateAndNormalizeTemplate(&tpl); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.store.SaveTemplate(c.Request.Context(), &tpl); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, tpl)
}

// Delete 删除设备模板。
func (h *TemplateHandler) Delete(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if err := h.store.DeleteTemplate(c.Request.Context(), id); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": id, "deleted": true})
}

func (h *TemplateHandler) validateAndNormalizeTemplate(tpl *core.DeviceTemplate) error {
	tpl.Name = strings.TrimSpace(tpl.Name)
	tpl.Driver = strings.TrimSpace(tpl.Driver)
	if tpl.Name == "" {
		return errMissingField("name")
	}
	if tpl.Driver == "" {
		return errMissingField("driver")
	}
	grpCfg, err := h.runner.DefaultGroupConfig(tpl.Driver, tpl.GroupConfig)
	if err != nil {
		return err
	}
	if err := h.runner.ValidateGroupConfig(tpl.Driver, grpCfg); err != nil {
		return err
	}
	tpl.GroupConfig = grpCfg

	seenNames := make(map[string]struct{}, len(tpl.Tags))
	for i := range tpl.Tags {
		tt := &tpl.Tags[i]
		tt.Name = strings.TrimSpace(tt.Name)
		if tt.Name == "" {
			return fmt.Errorf("tag[%d]: name is required", i)
		}
		if _, dup := seenNames[tt.Name]; dup {
			return fmt.Errorf("duplicate tag name in template: %s", tt.Name)
		}
		seenNames[tt.Name] = struct{}{}
		tmp := tt.ToTag("", "", 0)
		tmp.SyncLegacyToConfig()
		cfg, err := h.runner.DefaultTagConfig(tpl.Driver, tmp.Config)
		if err != nil {
			return fmt.Errorf("tag %s: %w", tt.Name, err)
		}
		if err := h.runner.ValidateTagConfig(tpl.Driver, cfg); err != nil {
			return fmt.Errorf("tag %s: %w", tt.Name, err)
		}
		tt.Config = cfg
		if tt.Access == "" {
			tt.Access = core.AccessRO
		}
	}
	return nil
}

// Apply 根据模板和目标南向连接快速创建采集组与批量点位。
func (h *TemplateHandler) Apply(c *gin.Context) {
	ctx := c.Request.Context()
	tplID := strings.TrimSpace(c.Param("id"))
	tpl, err := h.store.GetTemplate(ctx, tplID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if tpl == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}

	var req struct {
		ConnectionID  string                      `json:"connectionId"`
		GroupID       string                      `json:"groupId"`
		Name          string                      `json:"name"`
		Description   string                      `json:"description"`
		Mode          string                      `json:"mode"`
		IntervalMs    int                         `json:"intervalMs"`
		Enabled       *bool                       `json:"enabled"`
		NorthAppID    string                      `json:"northAppId"`
		Bindings      []core.GroupNorthAppBinding `json:"bindings"`
		Device        core.DeviceConfig           `json:"device"`
		GroupConfig   map[string]interface{}      `json:"groupConfig"`
		AddressOffset int                         `json:"addressOffset"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	req.ConnectionID = strings.TrimSpace(req.ConnectionID)
	if req.ConnectionID == "" {
		errResp(c, http.StatusBadRequest, errMissingField("connectionId"))
		return
	}
	conn, err := h.store.GetConnection(ctx, req.ConnectionID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if conn == nil {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "connection not found"})
		return
	}
	if conn.Driver != tpl.Driver {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: fmt.Sprintf("connection driver %q does not match template driver %q", conn.Driver, tpl.Driver)})
		return
	}

	mergedGroupCfg := make(map[string]interface{}, len(tpl.GroupConfig)+len(req.GroupConfig))
	for k, v := range tpl.GroupConfig {
		mergedGroupCfg[k] = v
	}
	for k, v := range req.GroupConfig {
		mergedGroupCfg[k] = v
	}
	normGroupCfg, err := h.runner.DefaultGroupConfig(conn.Driver, mergedGroupCfg)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.runner.ValidateGroupConfig(conn.Driver, normGroupCfg); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}

	groupID := strings.TrimSpace(req.GroupID)
	if groupID == "" {
		groupID = uuid.NewString()
	}
	if existing, err := h.store.GetGroup(ctx, groupID); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	} else if existing != nil {
		errResp(c, http.StatusConflict, &simpleErr{msg: "group id already exists"})
		return
	}

	groupName := strings.TrimSpace(req.Name)
	if groupName == "" {
		groupName = tpl.Name
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = core.GroupModePoll
	}
	if mode != core.GroupModePoll && mode != core.GroupModeSubscribe {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "mode must be 'poll' or 'subscribe'"})
		return
	}
	intervalMs := req.IntervalMs
	if intervalMs == 0 {
		intervalMs = 1000
	}
	if intervalMs < 50 {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "intervalMs must be at least 50"})
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	g := core.Group{
		ID:           groupID,
		Name:         groupName,
		Description:  req.Description,
		ConnectionID: conn.ID,
		Driver:       conn.Driver,
		Mode:         mode,
		IntervalMs:   intervalMs,
		Config:       normGroupCfg,
		Enabled:      enabled,
		NorthAppID:   req.NorthAppID,
		Bindings:     req.Bindings,
		Device:       req.Device,
	}
	gh := NewGroupHandler(h.runner, h.store)
	if err := gh.validateNorthBindings(ctx, &g, nil); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}

	tags := make([]core.Tag, 0, len(tpl.Tags))
	for _, tt := range tpl.Tags {
		t := tt.ToTag(g.ID, uuid.NewString(), req.AddressOffset)
		t.SyncLegacyToConfig()
		cfg, err := h.runner.DefaultTagConfig(conn.Driver, t.Config)
		if err != nil {
			errResp(c, http.StatusBadRequest, err)
			return
		}
		t.Config = cfg
		if err := h.runner.ValidateTagConfig(conn.Driver, t.Config); err != nil {
			errResp(c, http.StatusBadRequest, fmt.Errorf("tag %s: %w", t.Name, err))
			return
		}
		if err := h.runner.ValidateTagForConnection(ctx, conn, t); err != nil {
			errResp(c, http.StatusBadRequest, fmt.Errorf("tag %s: %w", t.Name, err))
			return
		}
		tags = append(tags, t)
	}

	if err := h.store.CreateGroup(ctx, &g); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	for i := range tags {
		if err := h.store.SaveTag(ctx, &tags[i]); err != nil {
			_ = h.store.DeleteGroup(ctx, g.ID)
			errResp(c, http.StatusBadRequest, err)
			return
		}
	}
	if g.Enabled && conn.Enabled {
		if err := h.runner.Reload(ctx, g.ID); err != nil {
			_ = h.store.DeleteGroup(ctx, g.ID)
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}
	if err := h.store.PopulateGroupDriver(&g); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	redactGroupSecrets(&g)
	c.JSON(http.StatusOK, gin.H{"group": g, "tags": tags})
}

// SaveFromGroup 将现有采集组的配置和点位表另存为可复用设备模板。
func (h *TemplateHandler) SaveFromGroup(c *gin.Context) {
	ctx := c.Request.Context()
	groupID := strings.TrimSpace(c.Param("id"))
	group, err := h.store.GetGroup(ctx, groupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if group == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	tags, err := h.store.ListTagsByGroup(ctx, groupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}

	var req struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			errResp(c, http.StatusBadRequest, err)
			return
		}
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = group.Name + " Template"
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = group.Description
	}
	tplID := strings.TrimSpace(req.ID)
	if tplID == "" {
		tplID = uuid.NewString()
	}

	tplTags := make([]core.TemplateTag, 0, len(tags))
	for _, t := range tags {
		if t != nil {
			tplTags = append(tplTags, core.TemplateTagFromTag(*t))
		}
	}
	cfgCopy := make(map[string]interface{}, len(group.Config))
	for k, v := range group.Config {
		cfgCopy[k] = v
	}

	tpl := &core.DeviceTemplate{
		ID:          tplID,
		Name:        name,
		Driver:      group.Driver,
		Description: desc,
		GroupConfig: cfgCopy,
		Tags:        tplTags,
	}
	if err := h.store.SaveTemplate(ctx, tpl); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, tpl)
}
