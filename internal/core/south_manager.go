package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.uber.org/zap"
)

// initConnections 启动所有 enabled 的南向连接。
func (r *Runner) initConnections(ctx context.Context) error {
	conns, err := r.store.ListEnabledConnections(ctx)
	if err != nil {
		return err
	}
	for _, conn := range conns {
		if err := r.startConnection(ctx, conn); err != nil {
			zap.L().Error("start connection failed",
				zap.String("connectionId", conn.ID),
				zap.String("driver", conn.Driver),
				zap.Error(err))
		}
	}
	return nil
}

// startConnection 实例化南向插件并开启南向连接。
func (r *Runner) startConnection(ctx context.Context, conn *Connection) error {
	if err := conn.UnmarshalConfig(); err != nil {
		return err
	}
	connCtx, cancel := context.WithCancel(ctx)
	r.mu.RLock()
	old := r.connections[conn.ID]
	r.mu.RUnlock()

	driver, err := r.drivers.CreateLifecycle(connCtx, conn.Driver, DriverConfig{
		GroupID:        conn.ID, // 使用通道 ID 作为驱动组标识
		Config:         conn.Config,
		ReadTimeout:    r.readTimeout,
		WriteTimeout:   r.writeTimeout,
		ReconnectDelay: r.reconnectDelay,
	})
	if err != nil {
		cancel()
		return fmt.Errorf("create southbound driver for connection %s: %w", conn.ID, err)
	}

	if tracer, ok := driver.(PacketTracer); ok {
		connID := conn.ID
		tracer.SetTraceHook(func(direction string, frame []byte, note string) {
			r.tracer.Record(connID, direction, frame, note)
		})
	}
	if pusher, ok := driver.(DataPusher); ok {
		pusher.SetPushHandler(func(groupID string, values []TagValue) {
			r.handleDriverPush(groupID, values)
		})
	}

	if err := driver.Connect(connCtx); err != nil {
		// 热更新时优先保住仍然健康的旧连接，避免错误配置打断现有采集。
		if old != nil && old.driver != nil && old.driver.Status().Connected {
			_ = driver.Disconnect()
			cancel()
			return fmt.Errorf("connect replacement for connection %s: %w", conn.ID, err)
		}
		zap.L().Warn("initial connection connect failed, it will automatically reconnect inside driver",
			zap.String("connectionId", conn.ID),
			zap.Error(err))
	}

	newRt := &connectionRuntime{
		conn:   conn,
		driver: driver,
		cancel: cancel,
	}

	var groupsToSync []*Group
	r.mu.Lock()
	r.connections[conn.ID] = newRt
	// 更新当前可能已有的引用该 Connection 的 Group 运行时
	for _, gr := range r.groups {
		if gr.group.ConnectionID == conn.ID {
			gr.setConnection(newRt)
			groupsToSync = append(groupsToSync, gr.group)
		}
	}
	r.mu.Unlock()

	if syncer, ok := driver.(GroupSyncer); ok {
		for _, g := range groupsToSync {
			if err := syncer.SyncGroup(connCtx, g, toTagPtrSlice(g.Tags)); err != nil {
				zap.L().Warn("sync group on replacement connection failed",
					zap.String("connectionId", conn.ID),
					zap.String("groupId", g.ID),
					zap.Error(err))
			}
		}
	}

	if old != nil {
		closeConnection(old)
	}

	zap.L().Info("physical connection started",
		zap.String("connectionId", conn.ID),
		zap.String("driver", conn.Driver),
		zap.String("name", conn.Name))
	return nil
}

// closeConnection 关闭物理连接。
func closeConnection(connRt *connectionRuntime) {
	if connRt == nil {
		return
	}
	if err := connRt.acquire(context.Background()); err != nil {
		return
	}
	defer connRt.release()
	if pusher, ok := connRt.driver.(DataPusher); ok {
		pusher.SetPushHandler(nil)
	}
	if tracer, ok := connRt.driver.(PacketTracer); ok {
		tracer.SetTraceHook(nil)
	}
	if connRt.driver != nil {
		_ = connRt.driver.Disconnect()
	}
	if connRt.cancel != nil {
		connRt.cancel()
	}
}

// ReloadConnection 重新加载单个南向连接（用于 Web API 触发的热更新）。
func (r *Runner) ReloadConnection(ctx context.Context, connID string) error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	if r.bgCancel == nil {
		return fmt.Errorf("runner not started")
	}
	conn, err := r.store.GetConnection(ctx, connID)
	if err != nil {
		return err
	}

	if conn == nil || !conn.Enabled {
		r.stopConnectionRuntime(connID)
		return nil
	}

	if err := r.startConnection(r.bgCtx, conn); err != nil {
		return err
	}
	groups, err := r.store.ListEnabledGroups(ctx)
	if err != nil {
		return fmt.Errorf("list groups after connection reload: %w", err)
	}
	for _, group := range groups {
		if group.ConnectionID != connID {
			continue
		}
		r.mu.RLock()
		_, running := r.groups[group.ID]
		r.mu.RUnlock()
		if !running {
			if err := r.startGroup(r.bgCtx, group); err != nil {
				return fmt.Errorf("restart group %s after connection reload: %w", group.ID, err)
			}
		}
	}
	return nil
}

// TestConnection 创建临时南向驱动实例测试连通性后立即释放，不影响运行态。
func (r *Runner) TestConnection(ctx context.Context, driverName string, config map[string]interface{}) (time.Duration, error) {
	started := time.Now()
	testCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	driver, err := r.drivers.CreateLifecycle(testCtx, driverName, DriverConfig{
		GroupID:        "connection-test",
		Config:         config,
		ReadTimeout:    r.readTimeout,
		WriteTimeout:   r.writeTimeout,
		ReconnectDelay: r.reconnectDelay,
	})
	if err != nil {
		return time.Since(started), err
	}
	defer func() { _ = driver.Disconnect() }()
	if err := driver.Connect(testCtx); err != nil {
		return time.Since(started), err
	}
	return time.Since(started), nil
}

// stopConnectionRuntime 停止一个连接及其依赖采集组，但保留数据库配置。
func (r *Runner) stopConnectionRuntime(connID string) {
	r.mu.Lock()
	connection := r.connections[connID]
	delete(r.connections, connID)
	groups := make([]*groupRuntime, 0)
	for groupID, gr := range r.groups {
		if gr.group.ConnectionID != connID {
			continue
		}
		delete(r.groups, groupID)
		groups = append(groups, gr)
	}
	r.mu.Unlock()
	for _, gr := range groups {
		gr.cancel()
		if gr.unsub != nil {
			gr.unsub()
		}
	}
	for _, gr := range groups {
		gr.wg.Wait()
		if connection != nil && connection.driver != nil {
			if syncer, ok := connection.driver.(GroupSyncer); ok {
				_ = syncer.RemoveGroup(context.Background(), gr.group.ID)
			}
		}
		r.deregisterGroupFromNorths(gr.group, gr.northHandlers())
		r.valueCache.DeleteGroup(gr.group.ID)
		r.pipeline.ResetGroup(gr.group.ID)
	}
	closeConnection(connection)
}

// BrowseConnection 浏览指定物理连接下的设备节点（支持 NodeBrowser 接口的南向驱动）。
func (r *Runner) BrowseConnection(ctx context.Context, connID, nodeID string) ([]NodeItem, error) {
	r.mu.RLock()
	connRt := r.connections[connID]
	r.mu.RUnlock()
	if connRt == nil || connRt.driver == nil {
		return nil, errors.New("connection not running")
	}
	browser, ok := connRt.driver.(NodeBrowser)
	if !ok || !r.driverSupports(connRt, "browse") {
		return nil, fmt.Errorf("driver %s does not support browse", connRt.conn.Driver)
	}
	if err := connRt.acquire(ctx); err != nil {
		return nil, err
	}
	defer connRt.release()
	return browser.Browse(ctx, nodeID)
}

// BrowseOPCUA 浏览指定 OPC UA 采集组的节点树（保留兼容）。
func (r *Runner) BrowseOPCUA(ctx context.Context, groupID string, nodeID string) ([]NodeItem, error) {
	r.mu.RLock()
	gr := r.groups[groupID]
	r.mu.RUnlock()
	if gr == nil {
		return nil, errors.New("device group not running")
	}
	connRt := gr.connection()
	if connRt == nil || connRt.driver == nil {
		return nil, errors.New("connection not running")
	}
	browser, ok := connRt.driver.(NodeBrowser)
	if !ok || !r.driverSupports(connRt, "browse") {
		return nil, fmt.Errorf("driver %s does not support browse", connRt.conn.Driver)
	}
	if err := connRt.acquire(ctx); err != nil {
		return nil, err
	}
	defer connRt.release()
	return browser.Browse(ctx, nodeID)
}

// ValidateTagForConnection 使用对应南向驱动的 TagValidator 校验点位定义（如未连接则尝试临时创建实例校验）。
func (r *Runner) ValidateTagForConnection(ctx context.Context, conn *Connection, tag Tag) error {
	if conn == nil {
		return nil
	}
	r.mu.RLock()
	connRt := r.connections[conn.ID]
	r.mu.RUnlock()
	if connRt != nil && connRt.driver != nil {
		if validator, ok := connRt.driver.(TagValidator); ok {
			return validator.ValidateTag(tag)
		}
		return nil
	}
	if err := conn.UnmarshalConfig(); err != nil {
		return err
	}
	driver, err := r.drivers.CreateLifecycle(ctx, conn.Driver, DriverConfig{
		GroupID:        conn.ID,
		Config:         conn.Config,
		ReadTimeout:    r.readTimeout,
		WriteTimeout:   r.writeTimeout,
		ReconnectDelay: r.reconnectDelay,
	})
	if err != nil {
		return nil
	}
	if validator, ok := driver.(TagValidator); ok {
		return validator.ValidateTag(tag)
	}
	return nil
}

// handleDriverPush 处理支持订阅/推送模式的南向驱动主动上报的一批点位值。
func (r *Runner) handleDriverPush(groupID string, pushed []TagValue) {
	if len(pushed) == 0 {
		return
	}
	r.mu.RLock()
	gr := r.groups[groupID]
	r.mu.RUnlock()
	if gr == nil || gr.group == nil {
		return
	}
	r.publishGroupValues(gr, pushed, time.Now(), nil)
}

func (r *Runner) driverSupports(connRt *connectionRuntime, capability string) bool {
	if connRt == nil || connRt.conn == nil {
		return false
	}
	descriptor, ok := r.drivers.Descriptor(connRt.conn.Driver)
	if !ok || descriptor.Runtime != "external-process" {
		return true
	}
	for _, current := range descriptor.Capabilities {
		if current == capability {
			return true
		}
	}
	return false
}
