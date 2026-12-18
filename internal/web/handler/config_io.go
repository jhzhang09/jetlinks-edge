package handler

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

// GatewayConfigBundle 表示可导出的完整边缘网关配置快照（敏感字段已脱敏）。
type GatewayConfigBundle struct {
	Version     string                      `json:"version"`
	ExportedAt  time.Time                   `json:"exportedAt"`
	Connections []core.Connection           `json:"connections"`
	NorthApps   []core.NorthApp             `json:"northApps"`
	Groups      []core.Group                `json:"groups"`
	Bindings    []core.GroupNorthAppBinding `json:"bindings"`
	Tags        []core.Tag                  `json:"tags"`
	Templates   []core.DeviceTemplate       `json:"templates"`
	Rules       []core.EdgeRule             `json:"rules"`
}

// ConfigIOHandler 提供网关配置整包导出与导入。
type ConfigIOHandler struct {
	runner *core.Runner
	store  *store.Store
	rules  *core.RuleEngine
}

// NewConfigIOHandler 构造配置导入导出处理器。
func NewConfigIOHandler(r *core.Runner, s *store.Store, rules *core.RuleEngine) *ConfigIOHandler {
	return &ConfigIOHandler{runner: r, store: s, rules: rules}
}

// Export 导出网关全量业务配置 JSON（默认脱敏连接密钥和设备密码）。
func (h *ConfigIOHandler) Export(c *gin.Context) {
	ctx := c.Request.Context()
	conns, err := h.store.ListConnections(ctx)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	apps, err := h.store.ListNorthApps(ctx)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	groups, err := h.store.ListGroups(ctx)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	bindings, err := h.store.ListBindings(ctx, "", "")
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	templates, err := h.store.ListTemplates(ctx)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	rules, err := h.store.ListRules(ctx)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}

	bundle := GatewayConfigBundle{
		Version:     "1.0",
		ExportedAt:  time.Now().UTC(),
		Connections: make([]core.Connection, 0, len(conns)),
		NorthApps:   make([]core.NorthApp, 0, len(apps)),
		Groups:      make([]core.Group, 0, len(groups)),
		Bindings:    bindings,
		Tags:        []core.Tag{},
		Templates:   make([]core.DeviceTemplate, 0, len(templates)),
		Rules:       rules,
	}
	for _, conn := range conns {
		if conn == nil {
			continue
		}
		cp := *conn
		if redacted, err := h.runner.RedactDriverConfig(cp.Driver, cp.Config); err == nil {
			cp.Config = redacted
		} else {
			cp.Config = core.RedactUnknownConfig(cp.Config)
		}
		bundle.Connections = append(bundle.Connections, cp)
	}
	for _, app := range apps {
		if app == nil {
			continue
		}
		cp := *app
		if redacted, err := h.runner.RedactNorthConfig(cp.Type, cp.Config); err == nil {
			cp.Config = redacted
		} else {
			cp.Config = core.RedactUnknownConfig(cp.Config)
		}
		bundle.NorthApps = append(bundle.NorthApps, cp)
	}
	for _, g := range groups {
		if g == nil {
			continue
		}
		cp := *g
		redactGroupSecrets(&cp)
		cp.Tags = nil
		bundle.Groups = append(bundle.Groups, cp)

		gTags, err := h.store.ListTagsByGroup(ctx, cp.ID)
		if err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
		for _, t := range gTags {
			if t != nil {
				bundle.Tags = append(bundle.Tags, *t)
			}
		}
	}
	for _, tpl := range templates {
		if tpl != nil {
			bundle.Templates = append(bundle.Templates, *tpl)
		}
	}

	c.Header("Content-Disposition", `attachment; filename="jetlinks-edge-config.json"`)
	c.JSON(http.StatusOK, bundle)
}

// Import 导入网关配置快照，支持 ?mode=merge（默认合并）与 ?mode=replace（清空重写）。
func (h *ConfigIOHandler) Import(c *gin.Context) {
	ctx := c.Request.Context()
	mode := strings.ToLower(strings.TrimSpace(c.DefaultQuery("mode", "merge")))
	if mode != "merge" && mode != "replace" {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "mode must be 'merge' or 'replace'"})
		return
	}

	var bundle GatewayConfigBundle
	if err := c.ShouldBindJSON(&bundle); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}

	for i := range bundle.Connections {
		conn := &bundle.Connections[i]
		if strings.TrimSpace(conn.ID) == "" || strings.TrimSpace(conn.Driver) == "" {
			errResp(c, http.StatusBadRequest, fmt.Errorf("connections[%d] requires id and driver", i))
			return
		}
		existing, _ := h.store.GetConnection(ctx, conn.ID)
		var existingCfg map[string]interface{}
		if existing != nil {
			existingCfg = existing.Config
		}
		mergedCfg, err := h.runner.MergeDriverSensitiveConfig(conn.Driver, conn.Config, existingCfg)
		if err == nil {
			conn.Config = mergedCfg
		}
		if norm, err := h.runner.DefaultDriverConfig(conn.Driver, conn.Config); err == nil {
			conn.Config = norm
		}
	}

	for i := range bundle.NorthApps {
		app := &bundle.NorthApps[i]
		if strings.TrimSpace(app.ID) == "" || strings.TrimSpace(app.Type) == "" {
			errResp(c, http.StatusBadRequest, fmt.Errorf("northApps[%d] requires id and type", i))
			return
		}
		existing, _ := h.store.GetNorthApp(ctx, app.ID)
		var existingCfg map[string]interface{}
		if existing != nil {
			existingCfg = existing.Config
		}
		mergedCfg, err := h.runner.MergeNorthSensitiveConfig(app.Type, app.Config, existingCfg)
		if err == nil {
			app.Config = mergedCfg
		}
		if norm, err := h.runner.DefaultNorthConfig(app.Type, app.Config); err == nil {
			app.Config = norm
		}
	}

	for i := range bundle.Groups {
		g := &bundle.Groups[i]
		if strings.TrimSpace(g.ID) == "" || strings.TrimSpace(g.ConnectionID) == "" {
			errResp(c, http.StatusBadRequest, fmt.Errorf("groups[%d] requires id and connectionId", i))
			return
		}
		if g.Mode == "" {
			g.Mode = core.GroupModePoll
		}
		if g.IntervalMs <= 0 {
			g.IntervalMs = 1000
		}
		if g.Device.SecureKey == core.MaskedSecret {
			if existing, _ := h.store.GetGroup(ctx, g.ID); existing != nil {
				g.Device.SecureKey = existing.Device.SecureKey
			} else {
				g.Device.SecureKey = ""
			}
		}
	}

	var prevGroupIDs, prevConnIDs, prevNorthIDs []string
	if mode == "replace" {
		if oldGroups, err := h.store.ListGroups(ctx); err == nil {
			for _, g := range oldGroups {
				prevGroupIDs = append(prevGroupIDs, g.ID)
				_ = h.store.DeleteGroup(ctx, g.ID)
			}
		}
		if oldConns, err := h.store.ListConnections(ctx); err == nil {
			for _, cn := range oldConns {
				prevConnIDs = append(prevConnIDs, cn.ID)
				_ = h.store.DeleteConnection(ctx, cn.ID)
			}
		}
		if oldApps, err := h.store.ListNorthApps(ctx); err == nil {
			for _, app := range oldApps {
				prevNorthIDs = append(prevNorthIDs, app.ID)
				_ = h.store.DeleteNorthApp(ctx, app.ID)
			}
		}
		if oldTpls, err := h.store.ListTemplates(ctx); err == nil {
			for _, tpl := range oldTpls {
				_ = h.store.DeleteTemplate(ctx, tpl.ID)
			}
		}
		if oldRules, err := h.store.ListRules(ctx); err == nil {
			for _, r := range oldRules {
				_ = h.store.DeleteRule(ctx, r.ID)
			}
		}
	}

	for i := range bundle.Connections {
		if err := h.store.SaveConnection(ctx, &bundle.Connections[i]); err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}
	for i := range bundle.NorthApps {
		if err := h.store.SaveNorthApp(ctx, &bundle.NorthApps[i]); err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}
	for i := range bundle.Groups {
		if err := h.store.SaveGroup(ctx, &bundle.Groups[i]); err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}
	for i := range bundle.Bindings {
		if err := h.store.SaveBinding(ctx, &bundle.Bindings[i]); err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}
	for i := range bundle.Tags {
		t := bundle.Tags[i]
		t.SyncLegacyToConfig()
		if err := h.store.SaveTag(ctx, &t); err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}
	for i := range bundle.Templates {
		if err := h.store.SaveTemplate(ctx, &bundle.Templates[i]); err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}
	for i := range bundle.Rules {
		if err := h.store.SaveRule(ctx, &bundle.Rules[i]); err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}

	// 热同步运行时状态。
	for _, id := range prevGroupIDs {
		_ = h.runner.Reload(ctx, id)
	}
	for _, id := range prevConnIDs {
		_ = h.runner.ReloadConnection(ctx, id)
	}
	for _, id := range prevNorthIDs {
		_ = h.runner.ReloadNorthApp(ctx, id)
	}
	for _, app := range bundle.NorthApps {
		_ = h.runner.ReloadNorthApp(ctx, app.ID)
	}
	for _, cn := range bundle.Connections {
		_ = h.runner.ReloadConnection(ctx, cn.ID)
	}
	for _, g := range bundle.Groups {
		_ = h.runner.Reload(ctx, g.ID)
	}
	if h.rules != nil {
		_ = h.rules.Reload(ctx)
	}

	c.JSON(http.StatusOK, gin.H{
		"mode": mode,
		"imported": gin.H{
			"connections": len(bundle.Connections),
			"northApps":   len(bundle.NorthApps),
			"groups":      len(bundle.Groups),
			"bindings":    len(bundle.Bindings),
			"tags":        len(bundle.Tags),
			"templates":   len(bundle.Templates),
			"rules":       len(bundle.Rules),
		},
	})
}
