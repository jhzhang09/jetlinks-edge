package handler

import (
	"fmt"
	"net/http"
	"runtime"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/externalplugin"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

// DiagnosticsHandler 生成脱敏的边缘节点诊断支持包（用于离线排障）。
type DiagnosticsHandler struct {
	version string
	runner  *core.Runner
	store   *store.Store
	plugins *externalplugin.Manager
	alarms  *core.AlarmManager
	rules   *core.RuleEngine
}

// NewDiagnosticsHandler 构造诊断包处理器。
func NewDiagnosticsHandler(
	version string,
	runner *core.Runner,
	st *store.Store,
	plugins *externalplugin.Manager,
	alarms *core.AlarmManager,
	rules *core.RuleEngine,
) *DiagnosticsHandler {
	if version == "" {
		version = "dev"
	}
	return &DiagnosticsHandler{
		version: version,
		runner:  runner,
		store:   st,
		plugins: plugins,
		alarms:  alarms,
		rules:   rules,
	}
}

// Bundle 导出包含运行态、脱敏配置、队列摘要、插件状态、告警、规则运行态与审计日志的诊断 JSON。
func (h *DiagnosticsHandler) Bundle(c *gin.Context) {
	extendRequestWriteDeadline(c, largeTransferTimeout)
	ctx := c.Request.Context()
	now := time.Now().UTC()

	cfgBundle, err := buildRedactedConfigBundle(ctx, h.runner, h.store)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}

	var (
		startTime       time.Time
		eventBusDropped uint64
		connStatus      map[string]core.DriverStatus
		groupStatus     map[string]core.DriverStatus
		northApps       []core.NorthAppStatus
		queues          []core.NorthQueueSnapshot
	)
	if h.runner != nil {
		startTime = h.runner.StartTime()
		eventBusDropped = h.runner.EventBusDropped()
		connStatus = h.runner.ConnectionStatus()
		groupStatus = h.runner.Status()
		if apps, aErr := h.runner.ListNorthAppStatus(ctx); aErr == nil {
			northApps = apps
			queues = make([]core.NorthQueueSnapshot, 0, len(apps))
			for _, app := range apps {
				if snap, qErr := h.runner.InspectNorthAppQueue(ctx, app.ID, 10); qErr == nil && snap != nil {
					queues = append(queues, *snap)
				}
			}
		}
	}

	var pluginPayload interface{}
	if h.plugins != nil {
		pluginPayload = gin.H{
			"directory": h.plugins.Directory(),
			"items":     h.plugins.List(),
			"errors":    h.plugins.Errors(),
		}
	}

	activeAlarms := []core.AlarmRecord{}
	if h.alarms != nil {
		if items, _, aErr := h.alarms.List(ctx, core.AlarmFilter{Status: core.AlarmStatusActive, Limit: 100}); aErr == nil && items != nil {
			activeAlarms = items
		}
	} else if h.store != nil {
		if items, _, aErr := h.store.ListAlarms(ctx, core.AlarmFilter{Status: core.AlarmStatusActive, Limit: 100}); aErr == nil && items != nil {
			activeAlarms = items
		}
	}

	ruleRuntimes := []core.RuleRuntimeSnapshot{}
	var triggeredTotal uint64
	if h.rules != nil {
		ruleRuntimes = h.rules.RuntimeSnapshots()
		triggeredTotal = h.rules.TriggeredTotal()
	}

	recentAudits := []core.AuditEntry{}
	if h.store != nil {
		if rows, auErr := h.store.QueryAudits(ctx, core.AuditFilter{Limit: 50}); auErr == nil && rows != nil {
			recentAudits = rows
		}
	}

	filename := fmt.Sprintf("jetlinks-edge-diagnostics-%s.json", now.Format("20060102-150405"))
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	c.JSON(http.StatusOK, gin.H{
		"generatedAt":     now,
		"version":         h.version,
		"goVersion":       runtime.Version(),
		"os":              runtime.GOOS,
		"arch":            runtime.GOARCH,
		"runtime":         currentOperationRuntime(h.version, startTime, eventBusDropped),
		"config":          cfgBundle,
		"connections":     connStatus,
		"groups":          groupStatus,
		"northApps":       northApps,
		"queues":          queues,
		"externalPlugins": pluginPayload,
		"activeAlarms":    activeAlarms,
		"ruleRuntimes":    ruleRuntimes,
		"rulesTriggered":  triggeredTotal,
		"recentAudits":    recentAudits,
	})
}
