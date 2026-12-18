package handler

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

// ConnectionHandler 南向连接管理。
type ConnectionHandler struct {
	runner *core.Runner
	store  *store.Store
}

// NewConnectionHandler 构造器。
func NewConnectionHandler(r *core.Runner, s *store.Store) *ConnectionHandler {
	return &ConnectionHandler{runner: r, store: s}
}

// List 列出所有南向连接。
func (h *ConnectionHandler) List(c *gin.Context) {
	conns, err := h.store.ListConnections(c.Request.Context())
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	for _, conn := range conns {
		if err := h.redactConfig(conn); err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"items": conns})
}

// Get 通道详情。
func (h *ConnectionHandler) Get(c *gin.Context) {
	id := c.Param("id")
	conn, err := h.store.GetConnection(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if conn == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	if err := h.redactConfig(conn); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, conn)
}

// Create 新建通道。
func (h *ConnectionHandler) Create(c *gin.Context) {
	var conn core.Connection
	if err := c.ShouldBindJSON(&conn); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if conn.ID == "" {
		conn.ID = uuid.NewString()
	}
	existing, err := h.store.GetConnection(c.Request.Context(), conn.ID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if existing != nil {
		errResp(c, http.StatusConflict, &simpleErr{msg: "connection id already exists"})
		return
	}
	if conn.Driver == "" {
		errResp(c, http.StatusBadRequest, errMissingField("driver"))
		return
	}

	// 补全默认配置与参数校验
	config, err := h.runner.DefaultDriverConfig(conn.Driver, conn.Config)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	conn.Config = config
	if err := h.runner.ValidateDriverConfig(conn.Driver, conn.Config); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}

	if err := h.store.CreateConnection(c.Request.Context(), &conn); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}

	// 立即热加载运行（允许初始离线，由驱动自动重连）
	if conn.Enabled {
		if err := h.runner.ReloadConnection(c.Request.Context(), conn.ID); err != nil {
			zap.L().Warn("reload connection after create failed; config preserved",
				zap.String("connectionId", conn.ID), zap.Error(err))
		}
	}
	if err := h.redactConfig(&conn); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, conn)
}

// Update 更新通道。
func (h *ConnectionHandler) Update(c *gin.Context) {
	id := c.Param("id")
	existing, err := h.store.GetConnection(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if existing == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	var conn core.Connection
	if err := c.ShouldBindJSON(&conn); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	conn.ID = id
	conn.CreatedAt = existing.CreatedAt
	if conn.Driver == "" {
		errResp(c, http.StatusBadRequest, errMissingField("driver"))
		return
	}
	if conn.Driver != existing.Driver {
		hasGroups, err := h.store.HasGroupsByConnection(c.Request.Context(), id)
		if err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
		if hasGroups {
			errResp(c, http.StatusConflict, &simpleErr{msg: "cannot change driver while collection groups reference this connection"})
			return
		}
	}

	// 补全默认配置与参数校验；密码占位符表示保留原值。
	merged := conn.Config
	if conn.Driver == existing.Driver {
		merged, err = h.runner.MergeDriverSensitiveConfig(conn.Driver, conn.Config, existing.Config)
		if err != nil {
			errResp(c, http.StatusBadRequest, err)
			return
		}
	}
	config, err := h.runner.DefaultDriverConfig(conn.Driver, merged)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	conn.Config = config
	if err := h.runner.ValidateDriverConfig(conn.Driver, conn.Config); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}

	if err := h.store.SaveConnection(c.Request.Context(), &conn); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}

	// 热重启物理连接，不因远端设备暂不可达而回滚合法的配置保存。
	if err := h.runner.ReloadConnection(c.Request.Context(), id); err != nil {
		zap.L().Warn("reload connection after update failed; saved configuration retained",
			zap.String("connectionId", id), zap.Error(err))
	}
	if err := h.redactConfig(&conn); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, conn)
}

// Test 测试南向连接连通性（支持传入连接 ID 以复用已保存凭据）。
func (h *ConnectionHandler) Test(c *gin.Context) {
	var req struct {
		ID     string                 `json:"id"`
		Driver string                 `json:"driver"`
		Config map[string]interface{} `json:"config"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	cfg := req.Config
	if req.ID != "" {
		existing, err := h.store.GetConnection(c.Request.Context(), req.ID)
		if err != nil {
			errResp(c, http.StatusInternalServerError, err)
			return
		}
		if existing != nil {
			if req.Driver == "" {
				req.Driver = existing.Driver
			}
			if cfg == nil {
				cfg = existing.Config
			} else if req.Driver == existing.Driver {
				if merged, err := h.runner.MergeDriverSensitiveConfig(req.Driver, cfg, existing.Config); err == nil {
					cfg = merged
				}
			}
		}
	}
	if req.Driver == "" {
		errResp(c, http.StatusBadRequest, errMissingField("driver"))
		return
	}
	normCfg, err := h.runner.DefaultDriverConfig(req.Driver, cfg)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.runner.ValidateDriverConfig(req.Driver, normCfg); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	latency, err := h.runner.TestConnection(c.Request.Context(), req.Driver, normCfg)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{
			"connected": false,
			"latencyMs": int64(latency / time.Millisecond),
			"error":     err.Error(),
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"connected": true,
		"latencyMs": int64(latency / time.Millisecond),
	})
}

func (h *ConnectionHandler) redactConfig(conn *core.Connection) error {
	redacted, err := h.runner.RedactDriverConfig(conn.Driver, conn.Config)
	if err != nil {
		// 插件被卸载或缺失时降级按通用敏感键名脱敏，避免管理列表报错无法打开。
		conn.Config = core.RedactUnknownConfig(conn.Config)
		return nil
	}
	conn.Config = redacted
	return nil
}

// Delete 删除南向连接，并级联删除其采集组和点位。
func (h *ConnectionHandler) Delete(c *gin.Context) {
	id := c.Param("id")
	if err := h.store.DeleteConnection(c.Request.Context(), id); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.runner.ReloadConnection(c.Request.Context(), id); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": id})
}

// Drivers 获取可用的南向物理驱动插件元描述列表。
func (h *ConnectionHandler) Drivers(c *gin.Context) {
	descriptors := h.runner.DriverDescriptors()
	c.JSON(http.StatusOK, gin.H{"items": descriptors})
}

// GetTrace 查询南向物理连接的抓包开关与最近环形缓存帧列表。
func (h *ConnectionHandler) GetTrace(c *gin.Context) {
	id := c.Param("id")
	conn, err := h.store.GetConnection(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if conn == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	tracer := h.runner.Tracer()
	frames := tracer.List(id)
	if frames == nil {
		frames = []core.PacketFrame{}
	}
	c.JSON(http.StatusOK, gin.H{
		"connectionId": id,
		"enabled":      tracer.IsEnabled(id),
		"capacity":     tracer.Capacity(),
		"frames":       frames,
	})
}

// ToggleTrace 开启或关闭指定连接的原始报文抓包。
func (h *ConnectionHandler) ToggleTrace(c *gin.Context) {
	id := c.Param("id")
	conn, err := h.store.GetConnection(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if conn == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	h.runner.Tracer().SetEnabled(id, req.Enabled)
	c.JSON(http.StatusOK, gin.H{
		"connectionId": id,
		"enabled":      req.Enabled,
	})
}

// ClearTrace 清空指定连接的抓包缓存。
func (h *ConnectionHandler) ClearTrace(c *gin.Context) {
	id := c.Param("id")
	conn, err := h.store.GetConnection(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if conn == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	h.runner.Tracer().Clear(id)
	c.JSON(http.StatusOK, gin.H{
		"connectionId": id,
		"cleared":      true,
	})
}

// Browse 按物理连接直接浏览协议节点树（例如 OPC UA 节点地址浏览）。
func (h *ConnectionHandler) Browse(c *gin.Context) {
	id := c.Param("id")
	conn, err := h.store.GetConnection(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if conn == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	nodes, err := h.runner.BrowseConnection(c.Request.Context(), id, c.Query("nodeId"))
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if nodes == nil {
		nodes = []core.NodeItem{}
	}
	c.JSON(http.StatusOK, gin.H{"items": nodes})
}
