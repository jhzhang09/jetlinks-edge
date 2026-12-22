package handler

import (
	"context"
	"fmt"
	"net/http"
	"sort"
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

// ConfigDiffSection 描述单类配置资源在导入预览中的增删改 ID 列表。
type ConfigDiffSection struct {
	Add    []string `json:"add"`
	Update []string `json:"update"`
	Remove []string `json:"remove"`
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

func buildRedactedConfigBundle(ctx context.Context, runner *core.Runner, st *store.Store) (GatewayConfigBundle, error) {
	conns, err := st.ListConnections(ctx)
	if err != nil {
		return GatewayConfigBundle{}, err
	}
	apps, err := st.ListNorthApps(ctx)
	if err != nil {
		return GatewayConfigBundle{}, err
	}
	groups, err := st.ListGroups(ctx)
	if err != nil {
		return GatewayConfigBundle{}, err
	}
	bindings, err := st.ListBindings(ctx, "", "")
	if err != nil {
		return GatewayConfigBundle{}, err
	}
	templates, err := st.ListTemplates(ctx)
	if err != nil {
		return GatewayConfigBundle{}, err
	}
	rules, err := st.ListRules(ctx)
	if err != nil {
		return GatewayConfigBundle{}, err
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
		if runner != nil {
			if redacted, rErr := runner.RedactDriverConfig(cp.Driver, cp.Config); rErr == nil {
				cp.Config = redacted
			} else {
				cp.Config = core.RedactUnknownConfig(cp.Config)
			}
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
		if runner != nil {
			if redacted, rErr := runner.RedactNorthConfig(cp.Type, cp.Config); rErr == nil {
				cp.Config = redacted
			} else {
				cp.Config = core.RedactUnknownConfig(cp.Config)
			}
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

		gTags, err := st.ListTagsByGroup(ctx, cp.ID)
		if err != nil {
			return GatewayConfigBundle{}, err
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
	return bundle, nil
}

// Export 导出网关全量业务配置 JSON（默认脱敏连接密钥和设备密码）。
func (h *ConfigIOHandler) Export(c *gin.Context) {
	extendRequestWriteDeadline(c, largeTransferTimeout)
	bundle, err := buildRedactedConfigBundle(c.Request.Context(), h.runner, h.store)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.Header("Content-Disposition", `attachment; filename="jetlinks-edge-config.json"`)
	c.JSON(http.StatusOK, bundle)
}

func computeIDDiff(existingIDs, incomingIDs []string, isReplace bool) ConfigDiffSection {
	existingSet := make(map[string]struct{}, len(existingIDs))
	for _, id := range existingIDs {
		existingSet[id] = struct{}{}
	}
	incomingSet := make(map[string]struct{}, len(incomingIDs))
	add := []string{}
	update := []string{}
	for _, id := range incomingIDs {
		if _, dup := incomingSet[id]; dup {
			continue
		}
		incomingSet[id] = struct{}{}
		if _, exists := existingSet[id]; exists {
			update = append(update, id)
		} else {
			add = append(add, id)
		}
	}
	remove := []string{}
	if isReplace {
		for _, id := range existingIDs {
			if _, keep := incomingSet[id]; !keep {
				remove = append(remove, id)
			}
		}
	}
	sort.Strings(add)
	sort.Strings(update)
	sort.Strings(remove)
	return ConfigDiffSection{
		Add:    add,
		Update: update,
		Remove: remove,
	}
}

func (h *ConfigIOHandler) computeBundleDiff(ctx context.Context, bundle GatewayConfigBundle, isReplace bool) (map[string]ConfigDiffSection, error) {
	curConns, err := h.store.ListConnections(ctx)
	if err != nil {
		return nil, err
	}
	curApps, err := h.store.ListNorthApps(ctx)
	if err != nil {
		return nil, err
	}
	curGroups, err := h.store.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	curBindings, err := h.store.ListBindings(ctx, "", "")
	if err != nil {
		return nil, err
	}
	curTemplates, err := h.store.ListTemplates(ctx)
	if err != nil {
		return nil, err
	}
	curRules, err := h.store.ListRules(ctx)
	if err != nil {
		return nil, err
	}

	var exConn, exApp, exGrp, exTag, exBind, exTpl, exRule []string
	for _, x := range curConns {
		if x != nil {
			exConn = append(exConn, x.ID)
		}
	}
	for _, x := range curApps {
		if x != nil {
			exApp = append(exApp, x.ID)
		}
	}
	for _, x := range curGroups {
		if x != nil {
			exGrp = append(exGrp, x.ID)
			if tags, tErr := h.store.ListTagsByGroup(ctx, x.ID); tErr == nil {
				for _, t := range tags {
					if t != nil {
						exTag = append(exTag, t.ID)
					}
				}
			}
		}
	}
	for _, x := range curBindings {
		exBind = append(exBind, x.GroupID+":"+x.NorthAppID)
	}
	for _, x := range curTemplates {
		if x != nil {
			exTpl = append(exTpl, x.ID)
		}
	}
	for _, x := range curRules {
		exRule = append(exRule, x.ID)
	}

	var inConn, inApp, inGrp, inTag, inBind, inTpl, inRule []string
	for _, x := range bundle.Connections {
		inConn = append(inConn, x.ID)
	}
	for _, x := range bundle.NorthApps {
		inApp = append(inApp, x.ID)
	}
	for _, x := range bundle.Groups {
		inGrp = append(inGrp, x.ID)
	}
	for _, x := range bundle.Tags {
		inTag = append(inTag, x.ID)
	}
	for _, x := range bundle.Bindings {
		inBind = append(inBind, x.GroupID+":"+x.NorthAppID)
	}
	for _, x := range bundle.Templates {
		inTpl = append(inTpl, x.ID)
	}
	for _, x := range bundle.Rules {
		inRule = append(inRule, x.ID)
	}

	return map[string]ConfigDiffSection{
		"connections": computeIDDiff(exConn, inConn, isReplace),
		"northApps":   computeIDDiff(exApp, inApp, isReplace),
		"groups":      computeIDDiff(exGrp, inGrp, isReplace),
		"bindings":    computeIDDiff(exBind, inBind, isReplace),
		"tags":        computeIDDiff(exTag, inTag, isReplace),
		"templates":   computeIDDiff(exTpl, inTpl, isReplace),
		"rules":       computeIDDiff(exRule, inRule, isReplace),
	}, nil
}

// Import 导入网关配置快照，支持 ?mode=merge（默认合并）、?mode=replace（清空重写）与 ?dryRun=true（仅预览差异）。
func (h *ConfigIOHandler) Import(c *gin.Context) {
	extendRequestReadDeadline(c, largeTransferTimeout)
	extendRequestWriteDeadline(c, largeTransferTimeout)
	ctx := c.Request.Context()
	mode := strings.ToLower(strings.TrimSpace(c.DefaultQuery("mode", "merge")))
	if mode != "merge" && mode != "replace" {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "mode must be 'merge' or 'replace'"})
		return
	}
	dryRun := strings.EqualFold(strings.TrimSpace(c.Query("dryRun")), "true") || strings.TrimSpace(c.Query("dryRun")) == "1"

	var bundle GatewayConfigBundle
	if err := c.ShouldBindJSON(&bundle); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if mode == "replace" && configBundleEmpty(bundle) {
		errResp(c, http.StatusBadRequest, &simpleErr{msg: "replace import requires at least one object"})
		return
	}

	for i := range bundle.Connections {
		conn := &bundle.Connections[i]
		if strings.TrimSpace(conn.ID) == "" || strings.TrimSpace(conn.Driver) == "" {
			errResp(c, http.StatusBadRequest, fmt.Errorf("connections[%d] requires id and driver", i))
			return
		}
		if !dryRun {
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
	}

	for i := range bundle.NorthApps {
		app := &bundle.NorthApps[i]
		if strings.TrimSpace(app.ID) == "" || strings.TrimSpace(app.Type) == "" {
			errResp(c, http.StatusBadRequest, fmt.Errorf("northApps[%d] requires id and type", i))
			return
		}
		if !dryRun {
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
		if !dryRun && g.Device.SecureKey == core.MaskedSecret {
			if existing, _ := h.store.GetGroup(ctx, g.ID); existing != nil {
				g.Device.SecureKey = existing.Device.SecureKey
			} else {
				g.Device.SecureKey = ""
			}
		}
	}
	for i := range bundle.Bindings {
		b := bundle.Bindings[i]
		if strings.TrimSpace(b.GroupID) == "" || strings.TrimSpace(b.NorthAppID) == "" {
			errResp(c, http.StatusBadRequest, fmt.Errorf("bindings[%d] requires groupId and northAppId", i))
			return
		}
	}

	if dryRun {
		diff, err := h.computeBundleDiff(ctx, bundle, mode == "replace")
		if err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"dryRun": true,
			"mode":   mode,
			"diff":   diff,
		})
		return
	}

	var prevGroupIDs, prevConnIDs, prevNorthIDs []string
	if mode == "replace" {
		oldGroups, err := h.store.ListGroups(ctx)
		if err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
		for _, g := range oldGroups {
			prevGroupIDs = append(prevGroupIDs, g.ID)
		}
		oldConns, err := h.store.ListConnections(ctx)
		if err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
		for _, cn := range oldConns {
			prevConnIDs = append(prevConnIDs, cn.ID)
		}
		oldApps, err := h.store.ListNorthApps(ctx)
		if err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
		for _, app := range oldApps {
			prevNorthIDs = append(prevNorthIDs, app.ID)
		}
	}

	if err := h.store.ApplyConfigSnapshot(ctx, store.ConfigSnapshot{
		Connections: bundle.Connections,
		NorthApps:   bundle.NorthApps,
		Groups:      bundle.Groups,
		Bindings:    bundle.Bindings,
		Tags:        bundle.Tags,
		Templates:   bundle.Templates,
		Rules:       bundle.Rules,
	}, mode == "replace"); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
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

func configBundleEmpty(bundle GatewayConfigBundle) bool {
	return len(bundle.Connections) == 0 &&
		len(bundle.NorthApps) == 0 &&
		len(bundle.Groups) == 0 &&
		len(bundle.Bindings) == 0 &&
		len(bundle.Tags) == 0 &&
		len(bundle.Templates) == 0 &&
		len(bundle.Rules) == 0
}
