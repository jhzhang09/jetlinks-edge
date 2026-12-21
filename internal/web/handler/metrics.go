package handler

import (
	"bytes"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

// MetricsHandler 以 Prometheus 文本暴露格式 v0.0.4 输出网关核心运行指标。
type MetricsHandler struct {
	runner *core.Runner
	store  *store.Store
	alarms *core.AlarmManager
	rules  *core.RuleEngine
}

// NewMetricsHandler 构造 Prometheus /metrics 处理器。
func NewMetricsHandler(r *core.Runner, s *store.Store, alarms *core.AlarmManager, rules *core.RuleEngine) *MetricsHandler {
	return &MetricsHandler{runner: r, store: s, alarms: alarms, rules: rules}
}

// Metrics 输出 Prometheus 文本格式指标（仅依赖标准库，无额外第三方包）。
func (h *MetricsHandler) Metrics(c *gin.Context) {
	ctx := c.Request.Context()
	var buf bytes.Buffer

	upVal := 0
	var uptimeSec float64
	var busDropped uint64
	if h.runner != nil {
		if h.runner.Ready() {
			upVal = 1
		}
		if st := h.runner.StartTime(); !st.IsZero() {
			uptimeSec = time.Since(st).Seconds()
		}
		busDropped = h.runner.EventBusDropped()
	}

	writeGauge(&buf, "jetlinks_edge_up", "Whether jetlinks-edge runtime is ready (1 = up).", float64(upVal))
	writeGauge(&buf, "jetlinks_edge_uptime_seconds", "Seconds since jetlinks-edge runner started.", uptimeSec)

	if h.store != nil && h.runner != nil {
		if conns, err := h.store.ListConnections(ctx); err == nil {
			connStates := h.runner.ConnectionStatus()
			writeGauge(&buf, "jetlinks_edge_connections_total", "Configured southbound connections.", float64(len(conns)))
			buf.WriteString("# HELP jetlinks_edge_connection_connected Whether southbound connection is currently connected.\n")
			buf.WriteString("# TYPE jetlinks_edge_connection_connected gauge\n")
			for _, cn := range conns {
				v := 0
				if st, ok := connStates[cn.ID]; ok && st.Connected {
					v = 1
				}
				fmt.Fprintf(&buf, "jetlinks_edge_connection_connected{connection_id=%q,driver=%q} %d\n", cn.ID, cn.Driver, v)
			}
		}

		if groups, err := h.store.ListGroups(ctx); err == nil {
			grpStates := h.runner.Status()
			writeGauge(&buf, "jetlinks_edge_groups_total", "Configured collection groups.", float64(len(groups)))
			buf.WriteString("# HELP jetlinks_edge_group_connected Whether group collection runtime is connected.\n")
			buf.WriteString("# TYPE jetlinks_edge_group_connected gauge\n")
			for _, g := range groups {
				v := 0
				if st, ok := grpStates[g.ID]; ok && st.Connected {
					v = 1
				}
				fmt.Fprintf(&buf, "jetlinks_edge_group_connected{group_id=%q,connection_id=%q,driver=%q} %d\n", g.ID, g.ConnectionID, g.Driver, v)
			}
		}

		if apps, err := h.runner.ListNorthAppStatus(ctx); err == nil {
			writeGauge(&buf, "jetlinks_edge_north_apps_total", "Configured northbound apps.", float64(len(apps)))
			buf.WriteString("# HELP jetlinks_edge_north_app_connected Whether northbound app is currently connected.\n")
			buf.WriteString("# TYPE jetlinks_edge_north_app_connected gauge\n")
			for _, a := range apps {
				v := 0
				if a.Connected {
					v = 1
				}
				fmt.Fprintf(&buf, "jetlinks_edge_north_app_connected{app_id=%q,type=%q} %d\n", a.ID, a.Type, v)
			}
			buf.WriteString("# HELP jetlinks_edge_north_queue_depth Current memory/disk pending count per northbound app.\n")
			buf.WriteString("# TYPE jetlinks_edge_north_queue_depth gauge\n")
			for _, a := range apps {
				diskDepth := a.Stats["queueDepth"]
				if diskDepth == 0 {
					diskDepth = a.Stats["diskQueueDepth"]
				}
				depth := diskDepth + a.Stats["deliveryQueued"]
				fmt.Fprintf(&buf, "jetlinks_edge_north_queue_depth{app_id=%q} %d\n", a.ID, depth)
			}
			buf.WriteString("# HELP jetlinks_edge_north_queue_bytes Current disk queue size in bytes per northbound app.\n")
			buf.WriteString("# TYPE jetlinks_edge_north_queue_bytes gauge\n")
			for _, a := range apps {
				qBytes := a.Stats["queueBytes"]
				if qBytes == 0 {
					qBytes = a.Stats["diskQueueBytes"]
				}
				fmt.Fprintf(&buf, "jetlinks_edge_north_queue_bytes{app_id=%q} %d\n", a.ID, qBytes)
			}
			buf.WriteString("# HELP jetlinks_edge_north_published_total Total messages delivered by northbound app.\n")
			buf.WriteString("# TYPE jetlinks_edge_north_published_total counter\n")
			for _, a := range apps {
				pub := a.Stats["deliverySucceeded"]
				if pub == 0 {
					pub = a.Stats["published"]
				}
				fmt.Fprintf(&buf, "jetlinks_edge_north_published_total{app_id=%q} %d\n", a.ID, pub)
			}
			buf.WriteString("# HELP jetlinks_edge_north_failed_total Total delivery failures recorded by northbound app.\n")
			buf.WriteString("# TYPE jetlinks_edge_north_failed_total counter\n")
			for _, a := range apps {
				failed := a.Stats["deliveryFailed"]
				if failed == 0 {
					failed = a.Stats["publishFailed"]
				}
				fmt.Fprintf(&buf, "jetlinks_edge_north_failed_total{app_id=%q} %d\n", a.ID, failed)
			}
		}
	}

	writeCounter(&buf, "jetlinks_edge_eventbus_dropped_total", "Total events dropped by internal EventBus subscribers.", float64(busDropped))

	var activeAlarms int64
	if h.alarms != nil {
		activeAlarms = h.alarms.ActiveCount(ctx)
	}
	writeGauge(&buf, "jetlinks_edge_alarms_active_total", "Number of currently active unresolved alarms.", float64(activeAlarms))

	var enabledRules int
	var triggeredRules uint64
	if h.rules != nil {
		enabledRules = h.rules.EnabledCount()
		triggeredRules = h.rules.TriggeredTotal()
	}
	writeGauge(&buf, "jetlinks_edge_rules_enabled_total", "Number of enabled local edge rules.", float64(enabledRules))
	writeCounter(&buf, "jetlinks_edge_rules_triggered_total", "Total number of times local edge rules have triggered.", float64(triggeredRules))

	if h.store != nil {
		bs := h.store.BackupStatus()
		writeCounter(&buf, "jetlinks_edge_backups_total", "Total number of SQLite snapshot backups created since start.", float64(bs.CreatedTotal))
		lastTs := float64(0)
		if bs.LastBackupAt != nil {
			lastTs = float64(bs.LastBackupAt.Unix())
		}
		writeGauge(&buf, "jetlinks_edge_last_backup_timestamp_seconds", "Unix timestamp of the latest SQLite snapshot backup.", lastTs)
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	writeGauge(&buf, "go_goroutines", "Number of goroutines that currently exist.", float64(runtime.NumGoroutine()))
	writeGauge(&buf, "go_memstats_alloc_bytes", "Number of bytes allocated and still in use.", float64(mem.Alloc))

	c.Data(http.StatusOK, "text/plain; version=0.0.4; charset=utf-8", buf.Bytes())
}

func writeGauge(buf *bytes.Buffer, name, help string, value float64) {
	if strings.Contains(name, " ") {
		return
	}
	fmt.Fprintf(buf, "# HELP %s %s\n# TYPE %s gauge\n%s %g\n", name, help, name, name, value)
}

func writeCounter(buf *bytes.Buffer, name, help string, value float64) {
	fmt.Fprintf(buf, "# HELP %s %s\n# TYPE %s counter\n%s %g\n", name, help, name, name, value)
}
