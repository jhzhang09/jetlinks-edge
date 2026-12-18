package core

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

var (
	// ErrTagWriteOnly 表示点位不允许读取。
	ErrTagWriteOnly = errors.New("tag is write-only")
	// ErrTagReadOnly 表示点位不允许写入。
	ErrTagReadOnly = errors.New("tag is read-only")
)

// Store 提供南向连接、采集组、点位和北向应用的持久化访问。
//
// 解耦于 *gorm.DB 的具体实现，便于后续切换到 PostgreSQL/MySQL。
// 约定：
//   - ListEnabledGroups: 列出所有启用的采集组
//   - SaveTagValue: 缓存点位最新值（可选落库）
type Store interface {
	ListEnabledGroups(ctx context.Context) ([]*Group, error)
	GetGroup(ctx context.Context, id string) (*Group, error)
	SaveGroup(ctx context.Context, g *Group) error
	DeleteGroup(ctx context.Context, id string) error
	SaveTag(ctx context.Context, t *Tag) error
	DeleteTag(ctx context.Context, id string) error
	ListTagsByGroup(ctx context.Context, groupID string) ([]*Tag, error)
	GetTag(ctx context.Context, id string) (*Tag, error)

	ListNorthApps(ctx context.Context) ([]*NorthApp, error)
	ListEnabledNorthApps(ctx context.Context) ([]*NorthApp, error)
	GetNorthApp(ctx context.Context, id string) (*NorthApp, error)
	CreateNorthApp(ctx context.Context, n *NorthApp) error
	SaveNorthApp(ctx context.Context, n *NorthApp) error
	DeleteNorthApp(ctx context.Context, id string) error

	ListEnabledConnections(ctx context.Context) ([]*Connection, error)
	GetConnection(ctx context.Context, id string) (*Connection, error)
	SaveConnection(ctx context.Context, conn *Connection) error
	DeleteConnection(ctx context.Context, id string) error
}

// Runner 是边缘网关运行时核心：
//   - 加载所有 enabled 的采集组
//   - 为每个采集组创建一个 goroutine，按 interval 周期采集
//   - 把采集结果路由到对应的北向应用
//   - 提供采集组/点位的热加载（Reload）
//
// 架构：北向应用（NorthApp）和采集组（Group）解耦。
//   - 启动时先初始化所有 enabled NorthApp（每个只创建一次）
//   - 多个 Group 可共享同一个 NorthApp（共享 MQTT 连接等资源）
//   - Group.northAppId 变化时只切换引用，不重建采集逻辑
//   - NorthApp 配置变化时只重启该实例，不影响其他 Group
type Runner struct {
	drivers *DriverRegistry
	north   *NorthRegistry
	store   Store

	mu sync.RWMutex
	// lastValsMu 独立保护高频采集缓存，避免点位值更新与低频运行时拓扑变更争用同一把锁。
	lastValsMu sync.RWMutex
	// lifecycleMu 串行化 Stop 与各类热更新，避免同一运行时被并发替换或重复启动。
	lifecycleMu sync.Mutex
	// northCallMu 保证北向实例热替换时，旧实例不会在 OnMessage 执行中被关闭。
	northCallMu sync.RWMutex
	groups      map[string]*groupRuntime
	lastVals    map[string]map[string]TagValue // groupID -> tagName -> last value

	// Connection 池：connID -> *connectionRuntime（南向连接实例）
	connections map[string]*connectionRuntime

	// NorthApp 池：appID -> *northAppRuntime（共享实例）
	northApps map[string]*northAppRuntime

	// eventBus 进程内消息事件总线
	eventBus *EventBus

	// bgCtx 是 Runner 内部的长寿命 context，所有采集组 goroutine 都派生自它。
	// 不能使用 Web 请求 context，否则 handler 返回后采集组会被立即取消。
	bgCtx    context.Context
	bgCancel context.CancelFunc

	readTimeout    time.Duration
	writeTimeout   time.Duration
	reconnectDelay time.Duration
	collectSem     chan struct{}
	startTime      time.Time
}

// EventBus 返回进程内事件总线实例。
func (r *Runner) EventBus() *EventBus {
	return r.eventBus
}

// EventBusDropped 返回进程内事件总线的累计丢弃数。
func (r *Runner) EventBusDropped() uint64 {
	return r.eventBus.Dropped()
}

// Ready 表示运行时已经启动且尚未进入停止状态。
func (r *Runner) Ready() bool {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	return r.bgCancel != nil
}

// RunnerOptions 配置采集调度器的并发和超时边界。
type RunnerOptions struct {
	MaxConcurrency int
	ReadTimeout    time.Duration
	WriteTimeout   time.Duration
	ReconnectDelay time.Duration
}

// northAppRuntime 单个北向应用的运行时。
type northAppRuntime struct {
	app     *NorthApp
	handler NorthMessageHandler
	cancel  context.CancelFunc
}

// connectionRuntime 单个物理连接通道的运行时。
type connectionRuntime struct {
	conn   *Connection
	driver DriverLifecycle
	cancel context.CancelFunc
	ioOnce sync.Once
	ioSem  chan struct{} // 连接级排他信号量，可被 context 取消且不会占用其他连接的全局并发槽
}

func (c *connectionRuntime) acquire(ctx context.Context) error {
	c.ioOnce.Do(func() { c.ioSem = make(chan struct{}, 1) })
	select {
	case c.ioSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *connectionRuntime) release() { <-c.ioSem }

// groupRuntime 单个采集组的运行时。
type groupRuntime struct {
	mu      sync.RWMutex
	group   *Group
	connRt  *connectionRuntime    // 关联的南向连接运行时
	norths  []NorthMessageHandler // 引用 runner.northApps 中的共享实例（可能为空）
	cancel  context.CancelFunc
	unsub   func() // 进程内 EventBus 取消订阅闭包
	lastRun time.Time
	wg      sync.WaitGroup // 用于等待采集协程完全退出，防止 Reload 时的并发竞态
}

func (g *groupRuntime) connection() *connectionRuntime {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.connRt
}

func (g *groupRuntime) setConnection(connRt *connectionRuntime) {
	g.mu.Lock()
	g.connRt = connRt
	g.mu.Unlock()
}

func (g *groupRuntime) northHandlers() []NorthMessageHandler {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return append([]NorthMessageHandler(nil), g.norths...)
}

func (g *groupRuntime) setNorthHandlers(norths []NorthMessageHandler) {
	g.mu.Lock()
	g.norths = append([]NorthMessageHandler(nil), norths...)
	g.mu.Unlock()
}

func (g *groupRuntime) setLastRun(lastRun time.Time) {
	g.mu.Lock()
	g.lastRun = lastRun
	g.mu.Unlock()
}

// NewRunner 创建 Runner。
func NewRunner(drivers *DriverRegistry, north *NorthRegistry, store Store, options ...RunnerOptions) *Runner {
	opts := RunnerOptions{
		MaxConcurrency: 100,
		ReadTimeout:    3 * time.Second,
		WriteTimeout:   3 * time.Second,
		ReconnectDelay: 5 * time.Second,
	}
	if len(options) > 0 {
		if options[0].MaxConcurrency > 0 {
			opts.MaxConcurrency = options[0].MaxConcurrency
		}
		if options[0].ReadTimeout > 0 {
			opts.ReadTimeout = options[0].ReadTimeout
		}
		if options[0].WriteTimeout > 0 {
			opts.WriteTimeout = options[0].WriteTimeout
		}
		if options[0].ReconnectDelay > 0 {
			opts.ReconnectDelay = options[0].ReconnectDelay
		}
	}
	return &Runner{
		drivers:        drivers,
		north:          north,
		store:          store,
		groups:         map[string]*groupRuntime{},
		connections:    map[string]*connectionRuntime{},
		lastVals:       map[string]map[string]TagValue{},
		northApps:      map[string]*northAppRuntime{},
		eventBus:       NewEventBus(),
		readTimeout:    opts.ReadTimeout,
		writeTimeout:   opts.WriteTimeout,
		reconnectDelay: opts.ReconnectDelay,
		collectSem:     make(chan struct{}, opts.MaxConcurrency),
		startTime:      time.Now(),
	}
}

// Start 初始化北向应用池、南向连接和采集组运行时。
func (r *Runner) Start(ctx context.Context) error {
	bgCtx, cancel := context.WithCancel(context.Background())
	r.bgCtx = bgCtx
	r.bgCancel = cancel

	// 1. 初始化所有启用的北向应用（共享实例）
	if err := r.initNorthApps(bgCtx); err != nil {
		return fmt.Errorf("init north apps: %w", err)
	}

	// 2. 初始化所有启用的物理连接通道
	if err := r.initConnections(bgCtx); err != nil {
		r.Stop()
		return fmt.Errorf("init connections: %w", err)
	}

	// 3. 加载并启动采集组
	groups, err := r.store.ListEnabledGroups(ctx)
	if err != nil {
		r.Stop()
		return fmt.Errorf("list groups: %w", err)
	}
	for _, g := range groups {
		if err := r.startGroup(bgCtx, g); err != nil {
			zap.L().Error("start group failed",
				zap.String("groupId", g.ID),
				zap.String("connectionId", g.ConnectionID),
				zap.Error(err))
		}
	}
	zap.L().Info("runner started",
		zap.Int("groups", len(groups)),
		zap.Int("connections", len(r.connections)),
		zap.Int("northApps", len(r.northApps)))
	return nil
}

// Stop 停止所有协程。
func (r *Runner) Stop() {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	if r.bgCancel != nil {
		r.bgCancel()
	}
	r.bgCancel = nil
	r.bgCtx = nil
	r.mu.Lock()
	groups := make([]*groupRuntime, 0, len(r.groups))
	for id, gr := range r.groups {
		groups = append(groups, gr)
		delete(r.groups, id)
	}
	northApps := make([]*northAppRuntime, 0, len(r.northApps))
	for _, app := range r.northApps {
		northApps = append(northApps, app)
	}
	r.northApps = map[string]*northAppRuntime{}

	connections := make([]*connectionRuntime, 0, len(r.connections))
	for id, connRt := range r.connections {
		connections = append(connections, connRt)
		delete(r.connections, id)
	}
	r.mu.Unlock()

	for _, gr := range groups {
		gr.cancel()
		if gr.unsub != nil {
			gr.unsub()
		}
	}
	// 先等待采集与上送协程退出，再关闭它们正在使用的连接和北向实例。
	for _, gr := range groups {
		gr.wg.Wait()
		for _, north := range gr.northHandlers() {
			if reg, ok := north.(northRegister); ok {
				reg.DeregisterGroup(gr.group)
			}
		}
	}
	for _, connRt := range connections {
		closeConnection(connRt)
	}
	for _, app := range northApps {
		closeNorthApp(app)
	}
}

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

	r.mu.Lock()
	r.connections[conn.ID] = &connectionRuntime{
		conn:   conn,
		driver: driver,
		cancel: cancel,
	}
	// 更新当前可能已有的引用该 Connection 的 Group 运行时
	for _, gr := range r.groups {
		if gr.group.ConnectionID == conn.ID {
			gr.setConnection(r.connections[conn.ID])
		}
	}
	r.mu.Unlock()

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
	if connRt.driver != nil {
		_ = connRt.driver.Disconnect()
	}
	if connRt.cancel != nil {
		connRt.cancel()
	}
}

// initNorthApps 启动所有 enabled 的北向应用（每个实例只创建一次）。
func (r *Runner) initNorthApps(ctx context.Context) error {
	apps, err := r.store.ListEnabledNorthApps(ctx)
	if err != nil {
		return err
	}
	for _, app := range apps {
		if err := r.startNorthApp(ctx, app); err != nil {
			zap.L().Error("start north app failed",
				zap.String("northAppId", app.ID),
				zap.String("type", app.Type),
				zap.Error(err))
		}
	}
	return nil
}

// startNorthApp 启动/重新启动单个北向应用实例。
// 已有同 ID 实例会被替换。
func (r *Runner) startNorthApp(ctx context.Context, app *NorthApp) error {
	if err := app.UnmarshalConfig(); err != nil {
		return err
	}
	appCtx, cancel := context.WithCancel(ctx)
	handler, err := r.north.CreateMessageHandler(appCtx, app.Type, NorthAppConfig{
		AppID:  app.ID,
		Config: app.Config,
		CommandExecutor: func(commandCtx context.Context, cmd NorthCommand) (NorthCommandReply, error) {
			cmd.NorthAppID = app.ID
			return r.executeNorthCommand(commandCtx, cmd)
		},
		GroupStatusProvider: r.groupStatus,
	})
	if err != nil {
		cancel()
		return fmt.Errorf("create north app: %w", err)
	}
	r.mu.RLock()
	old := r.northApps[app.ID]
	r.mu.RUnlock()
	if old != nil && northConnected(old.handler) && !northConnected(handler) {
		if lifecycle, ok := handler.(NorthLifecycle); ok {
			_ = lifecycle.Close()
		}
		cancel()
		return fmt.Errorf("replacement north app %s is not connected; keeping current instance", app.ID)
	}
	handler = newQueuedNorth(appCtx, handler)

	r.mu.Lock()
	groups := make([]*Group, 0)
	r.northApps[app.ID] = &northAppRuntime{
		app:     app,
		handler: handler,
		cancel:  cancel,
	}
	for _, gr := range r.groups {
		if HasNorthAppID(gr.group.NorthAppID, app.ID) {
			groups = append(groups, gr.group)
			gr.setNorthHandlers(r.lookupNorthsLocked(gr.group.NorthAppID))
		}
	}
	r.mu.Unlock()

	r.northCallMu.Lock()
	defer r.northCallMu.Unlock()
	if old != nil {
		for _, group := range groups {
			if reg, ok := old.handler.(northRegister); ok {
				reg.DeregisterGroup(group)
			}
		}
		closeNorthApp(old)
	}
	for _, group := range groups {
		if reg, ok := handler.(northRegister); ok {
			reg.RegisterGroup(group)
		}
	}
	zap.L().Info("north app started",
		zap.String("northAppId", app.ID),
		zap.String("type", app.Type),
		zap.String("name", app.Name))
	return nil
}

// ReloadNorthApp 重新加载单个北向应用（用于 API 触发）。
// 同时刷新所有引用此 NorthApp 的 Group 的引用（实例已替换）。
func (r *Runner) ReloadNorthApp(ctx context.Context, appID string) error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	if r.bgCancel == nil {
		return fmt.Errorf("runner not started")
	}
	app, err := r.store.GetNorthApp(ctx, appID)
	if err != nil {
		return err
	}
	if app == nil {
		return r.deleteNorthApp(appID, true)
	}
	if !app.Enabled {
		return r.deleteNorthApp(appID, false)
	}
	// 重建实例
	if err := r.startNorthApp(r.bgCtx, app); err != nil {
		return err
	}
	return nil
}

func northConnected(handler NorthMessageHandler) bool {
	reporter, ok := handler.(NorthStateReporter)
	if !ok {
		return true
	}
	state := reporter.State()
	return state != nil && state.Connected
}

// deleteNorthApp 停止并删除单个北向应用实例。
func (r *Runner) deleteNorthApp(appID string, detach bool) error {
	r.mu.Lock()
	old := r.northApps[appID]
	groups := make([]*Group, 0)
	delete(r.northApps, appID)
	for _, gr := range r.groups {
		if HasNorthAppID(gr.group.NorthAppID, appID) {
			groups = append(groups, gr.group)
			if detach {
				gr.group.NorthAppID = RemoveNorthAppID(gr.group.NorthAppID, appID)
			}
			gr.setNorthHandlers(r.lookupNorthsLocked(gr.group.NorthAppID))
		}
	}
	r.mu.Unlock()
	r.northCallMu.Lock()
	defer r.northCallMu.Unlock()
	if old != nil {
		for _, group := range groups {
			if reg, ok := old.handler.(northRegister); ok {
				reg.DeregisterGroup(group)
			}
		}
		closeNorthApp(old)
	}
	return nil
}

func closeNorthApp(app *northAppRuntime) {
	if app == nil {
		return
	}
	if lifecycle, ok := app.handler.(NorthLifecycle); ok {
		_ = lifecycle.Close()
	}
	if app.cancel != nil {
		app.cancel()
	}
}

// lookupNorthsLocked 内部：从池里查一组实例，解析逗号分隔的北向应用 ID 列表（不加锁，调用方需持锁）。
func (r *Runner) lookupNorthsLocked(appIDs string) []NorthMessageHandler {
	if appIDs == "" {
		return nil
	}
	var res []NorthMessageHandler
	parts := strings.Split(appIDs, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if nr, ok := r.northApps[part]; ok && nr.handler != nil {
			res = append(res, nr.handler)
		}
	}
	return res
}

// Reload 重新加载某个采集组（用于 Web API 触发的热更新）。
//
// 优化：当 productId/deviceId/northAppID 没有变化时，复用旧 group 在 north 的订阅
// （避免 reload 时不必要的 Unsubscribe → Subscribe 往返）。
func (r *Runner) Reload(ctx context.Context, groupID string) error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()

	g, err := r.store.GetGroup(ctx, groupID)
	if err != nil {
		return err
	}
	var preparedConnection *connectionRuntime
	if g != nil && g.Enabled {
		preparedConnection, err = r.prepareGroup(ctx, g)
		if err != nil {
			return err
		}
	}

	r.mu.Lock()
	old, hadOld := r.groups[groupID]
	if hadOld {
		old.cancel()
		if old.unsub != nil {
			old.unsub()
		}
	}
	r.mu.Unlock()

	if hadOld {
		// 释放全局锁之后，阻塞等待旧协程安全退出，以防并发读写底层物理接口
		old.wg.Wait()
	}

	if g == nil {
		// 已删除：注销旧 group 的订阅
		oldNorths := []NorthMessageHandler(nil)
		if hadOld {
			oldNorths = old.northHandlers()
		}
		if hadOld && len(oldNorths) > 0 {
			for _, north := range oldNorths {
				if dereg, ok := north.(northRegister); ok {
					dereg.DeregisterGroup(old.group)
				}
			}
		}
		if hadOld {
			r.mu.Lock()
			delete(r.groups, groupID)
			r.mu.Unlock()
		}
		return nil
	}
	if !g.Enabled {
		// 禁用：注销旧 group 的订阅
		oldNorths := []NorthMessageHandler(nil)
		if hadOld {
			oldNorths = old.northHandlers()
		}
		if hadOld && len(oldNorths) > 0 {
			for _, north := range oldNorths {
				if dereg, ok := north.(northRegister); ok {
					dereg.DeregisterGroup(old.group)
				}
			}
		}
		if hadOld {
			r.mu.Lock()
			delete(r.groups, groupID)
			r.mu.Unlock()
		}
		return nil
	}
	if r.bgCancel == nil {
		return fmt.Errorf("runner not started")
	}

	// 优化：设备身份/北向引用没变 → 复用订阅
	oldNorths := []NorthMessageHandler(nil)
	if hadOld {
		oldNorths = old.northHandlers()
	}
	if hadOld && len(oldNorths) > 0 &&
		old.group.NorthAppID == g.NorthAppID &&
		old.group.Device.ProductID == g.Device.ProductID &&
		old.group.Device.DeviceID == g.Device.DeviceID {
		// 不注销
	} else {
		// 设备身份/北向应用变了：注销旧的
		if hadOld && len(oldNorths) > 0 {
			for _, north := range oldNorths {
				if dereg, ok := north.(northRegister); ok {
					dereg.DeregisterGroup(old.group)
				}
			}
		}
	}

	if hadOld {
		r.mu.Lock()
		delete(r.groups, groupID)
		r.mu.Unlock()
		r.lastValsMu.Lock()
		delete(r.lastVals, groupID)
		r.lastValsMu.Unlock()
	}
	return r.startPreparedGroup(r.bgCtx, g, preparedConnection)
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

	// 重建南向连接。已运行 Group 会在 startConnection 中切换引用；
	// 之前因通道禁用而停止的 Group 在这里重新加载。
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
// 用于连接禁用、删除和外部插件热卸载。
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
		for _, north := range gr.northHandlers() {
			if reg, ok := north.(northRegister); ok {
				reg.DeregisterGroup(gr.group)
			}
		}
		r.lastValsMu.Lock()
		delete(r.lastVals, gr.group.ID)
		r.lastValsMu.Unlock()
	}
	closeConnection(connection)
}

// ReconcileExtensionTypes 使外部插件注册表变化立即反映到现有运行时。
// 移除的插件停止对应实例；新增或替换的插件重建对应连接和北向应用。
func (r *Runner) ReconcileExtensionTypes(
	ctx context.Context,
	driverTypes, northTypes, removedDriverTypes, removedNorthTypes []string,
) error {
	removedDrivers := stringSet(removedDriverTypes)
	removedNorth := stringSet(removedNorthTypes)
	driverSet := stringSet(driverTypes)
	northSet := stringSet(northTypes)

	connections, err := r.store.ListEnabledConnections(ctx)
	if err != nil {
		return err
	}
	for _, connection := range connections {
		if _, changed := driverSet[connection.Driver]; !changed {
			continue
		}
		if _, removed := removedDrivers[connection.Driver]; removed {
			r.lifecycleMu.Lock()
			r.stopConnectionRuntime(connection.ID)
			r.lifecycleMu.Unlock()
			continue
		}
		if err := r.ReloadConnection(ctx, connection.ID); err != nil {
			return fmt.Errorf("reload connection %s for plugin %s: %w", connection.ID, connection.Driver, err)
		}
	}

	apps, err := r.store.ListEnabledNorthApps(ctx)
	if err != nil {
		return err
	}
	for _, app := range apps {
		if _, changed := northSet[app.Type]; !changed {
			continue
		}
		if _, removed := removedNorth[app.Type]; removed {
			r.lifecycleMu.Lock()
			err = r.deleteNorthApp(app.ID, false)
			r.lifecycleMu.Unlock()
		} else {
			err = r.ReloadNorthApp(ctx, app.ID)
		}
		if err != nil {
			return fmt.Errorf("reload north app %s for plugin %s: %w", app.ID, app.Type, err)
		}
	}
	return nil
}

func stringSet(values []string) map[string]struct{} {
	out := make(map[string]struct{}, len(values))
	for _, value := range values {
		out[value] = struct{}{}
	}
	return out
}

// northRegister 可选接口：NorthApp 支持 RegisterGroup/DeregisterGroup 即可被多 Group 共享。
// 不实现该接口的 NorthApp 仍可工作（每个 group 独立管理订阅）。
type northRegister interface {
	RegisterGroup(g *Group) bool
	DeregisterGroup(g *Group)
}

// startGroup 内部：寻找南向连接、引用共享北向应用、注册下行路由并启动采集 goroutine。
func (r *Runner) startGroup(ctx context.Context, g *Group) error {
	connRt, err := r.prepareGroup(ctx, g)
	if err != nil {
		return err
	}
	return r.startPreparedGroup(ctx, g, connRt)
}

// prepareGroup 在停止旧运行时前完成配置、连接和点位校验。
// 热更新准备失败时，调用方可继续保留旧运行时，避免一次数据库或配置错误中断采集。
func (r *Runner) prepareGroup(ctx context.Context, g *Group) (*connectionRuntime, error) {
	if err := g.UnmarshalConfig(); err != nil {
		return nil, err
	}
	g.Interval = time.Duration(g.IntervalMs) * time.Millisecond
	if g.Interval <= 0 {
		g.Interval = time.Second
	}

	r.mu.RLock()
	connRt, connExists := r.connections[g.ConnectionID]
	r.mu.RUnlock()
	if !connExists || connRt == nil {
		return nil, fmt.Errorf("group %s references a non-running connection: %s", g.ID, g.ConnectionID)
	}

	// 加载点位
	tags, err := r.store.ListTagsByGroup(ctx, g.ID)
	if err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	g.Tags = toTagSlice(tags)
	return connRt, nil
}

func (r *Runner) startPreparedGroup(ctx context.Context, g *Group, connRt *connectionRuntime) error {
	grpCtx, cancel := context.WithCancel(ctx)
	gr := &groupRuntime{
		group:  g,
		connRt: connRt,
		cancel: cancel,
	}

	// 引用共享北向应用（如有）
	r.mu.Lock()
	gr.setNorthHandlers(r.lookupNorthsLocked(g.NorthAppID))
	r.mu.Unlock()

	// 注册 group 到 north（用于下行消息路由 + 按需订阅设备主题）
	norths := gr.northHandlers()
	if len(norths) > 0 {
		for _, north := range norths {
			if reg, ok := north.(northRegister); ok {
				if !reg.RegisterGroup(g) {
					zap.L().Warn("group register to north failed (missing productId/deviceId)",
						zap.String("groupId", g.ID))
				}
			}
		}
	}

	// 进程内事件桥接：当 EventBus 产生本 Group 采集的数据时，自动推送给关联的北向 Handler。
	if len(norths) > 0 {
		topic := fmt.Sprintf("south/connection/%s/group/%s/values", g.ConnectionID, g.ID)
		ch, unsubscribe := r.eventBus.Subscribe(topic, 100)
		gr.unsub = unsubscribe

		gr.wg.Add(1)
		go func() {
			defer gr.wg.Done()
			for {
				select {
				case <-grpCtx.Done():
					return
				case ev, ok := <-ch:
					if !ok {
						return
					}
					r.northCallMu.RLock()
					currentNorths := gr.northHandlers()
					if len(currentNorths) > 0 {
						if msg, ok := ev.Payload.(NorthMessage); ok {
							for _, north := range currentNorths {
								if err := north.OnMessage(grpCtx, msg); err != nil {
									zap.L().Warn("bridge north OnMessage failed",
										zap.String("groupId", g.ID),
										zap.Error(err))
								}
							}
						}
					}
					r.northCallMu.RUnlock()
				}
			}
		}()
	}

	gr.wg.Add(1)
	r.mu.Lock()
	r.groups[g.ID] = gr
	r.mu.Unlock()

	go func() {
		defer gr.wg.Done()
		r.runGroup(grpCtx, gr)
	}()
	return nil
}

// runGroup 单个采集组的采集循环。
func (r *Runner) runGroup(ctx context.Context, gr *groupRuntime) {
	g := gr.group
	zap.L().Info("group collection started",
		zap.String("groupId", g.ID),
		zap.String("connectionId", g.ConnectionID),
		zap.Duration("interval", g.Interval))

	// 错峰启动，避免所有采集组同时访问设备
	jitter := time.Duration(rand.Int63n(int64(g.Interval / 4)))
	timer := time.NewTimer(jitter)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			zap.L().Info("group collection stopped", zap.String("groupId", g.ID))
			return
		case <-timer.C:
			r.collectOnce(ctx, gr)
			timer.Reset(g.Interval)
		}
	}
}

// collectOnce 单次采集。
func (r *Runner) collectOnce(ctx context.Context, gr *groupRuntime) {
	zap.L().Debug("collectOnce entered", zap.String("groupId", gr.group.ID), zap.Int("tags", len(gr.group.Tags)))
	g := gr.group
	connRt := gr.connection()
	if connRt == nil {
		zap.L().Warn("group collect failed: physical connection runtime is nil", zap.String("groupId", g.ID))
		return
	}

	if len(g.Tags) == 0 {
		if err := connRt.acquire(ctx); err != nil {
			return
		}
		status := connRt.driver.Status()
		if !status.Connected {
			connCtx, connCancel := context.WithTimeout(ctx, 10*time.Second)
			err := connRt.driver.Connect(connCtx)
			connCancel()
			if err == nil {
				zap.L().Info("driver connected on tags-empty retry", zap.String("connectionId", connRt.conn.ID))
			}
		}
		connRt.release()
		return
	}

	// 在局部快照中合并逻辑组配置，避免周期采集与主动读写并发修改共享 Config map。
	tags := mergeGroupConfig(g.Tags, g.Config)
	reader, ok := connRt.driver.(TagReader)
	if !ok || !r.driverSupports(connRt, "polling") {
		zap.L().Warn("group collect skipped: driver does not support polling",
			zap.String("groupId", g.ID), zap.String("connectionId", connRt.conn.ID))
		return
	}
	// 先等待本物理连接，再占用全局并发槽。慢连接上的大量采集组不会挤占其他连接的容量。
	if err := connRt.acquire(ctx); err != nil {
		return
	}
	defer connRt.release()
	select {
	case r.collectSem <- struct{}{}:
		defer func() { <-r.collectSem }()
	case <-ctx.Done():
		return
	}

	readCtx, cancel := context.WithTimeout(ctx, r.readTimeout)

	values, err := reader.ReadTags(readCtx, tags)

	cancel()
	if len(values) > len(tags) {
		values = values[:len(tags)]
	}
	for len(values) < len(tags) {
		tag := tags[len(values)]
		values = append(values, TagValue{
			TagID:   tag.ID,
			Name:    tag.Name,
			Quality: QualityBad,
			Error:   "driver returned incomplete result",
		})
	}

	now := time.Now()
	changes := make([]TagValue, 0, len(values))
	for i, v := range values {
		// 注入时间与点位 ID
		if v.TagID == "" {
			v.TagID = tags[i].ID
		}
		if v.Name == "" {
			v.Name = tags[i].Name
		}
		v.Time = now
		if err != nil {
			v.Quality = QualityBad
			v.Error = err.Error()
		} else if v.Quality == "" {
			v.Quality = QualityGood
		}
		values[i] = v
		// 比较旧值后再更新缓存，保证变化检测使用的是上一次采集结果。
		if r.updateCachedValue(g.ID, v) {
			changes = append(changes, v)
		}
	}

	gr.setLastRun(now)

	reportValues := reportableValues(values)
	if len(reportValues) == 0 {
		zap.L().Debug("skip north property report because no good quality tag value",
			zap.String("groupId", g.ID))
		return
	}
	reportChanges := reportableValues(changes)

	// 将数据统一发布到进程内 EventBus
	topic := fmt.Sprintf("south/connection/%s/group/%s/values", g.ConnectionID, g.ID)
	r.eventBus.Publish(topic, Event{
		Topic:     topic,
		Type:      "values",
		Timestamp: now,
		Payload: NorthMessage{
			GroupID:   g.ID,
			ProductID: g.Device.ProductID,
			DeviceID:  g.Device.DeviceID,
			Type:      "property-report",
			Timestamp: now,
			Payload: map[string]interface{}{
				"properties": valuesToMap(reportValues),
				"changes":    valuesToMap(reportChanges),
			},
		},
	})
}

func (r *Runner) executeNorthCommand(ctx context.Context, cmd NorthCommand) (NorthCommandReply, error) {
	r.mu.RLock()
	var target *groupRuntime
	unauthorized := false
	if cmd.GroupID != "" {
		target = r.groups[cmd.GroupID]
		unauthorized = target != nil && cmd.NorthAppID != "" &&
			!HasNorthAppID(target.group.NorthAppID, cmd.NorthAppID)
	} else {
		for _, gr := range r.groups {
			if gr.group.Device.DeviceID == cmd.DeviceID &&
				(cmd.ProductID == "" || gr.group.Device.ProductID == cmd.ProductID) &&
				(cmd.NorthAppID == "" || HasNorthAppID(gr.group.NorthAppID, cmd.NorthAppID)) {
				target = gr
				break
			}
		}
	}
	r.mu.RUnlock()
	if unauthorized {
		return NorthCommandReply{ID: cmd.ID, Code: 403, Message: "device group is not bound to this north app"}, nil
	}
	if target == nil {
		return NorthCommandReply{ID: cmd.ID, Code: 404, Message: "device group not running"}, nil
	}
	// 由插件工厂闭包注入的 NorthAppID 已在持有 Runner 读锁时完成归属校验，
	// 不带 NorthAppID 的 Web API 与旧版内部调用仍保持原有行为。
	cmd.GroupID = target.group.ID
	cmd.ProductID = target.group.Device.ProductID

	switch cmd.Type {
	case "read-property":
		readCtx, cancel := context.WithTimeout(ctx, r.readTimeout)
		defer cancel()
		names := toStringSlice(cmd.Payload["properties"])
		properties := make(map[string]interface{}, len(names))
		for _, name := range names {
			tag, ok := findTagByName(target.group.Tags, name)
			if !ok {
				return NorthCommandReply{ID: cmd.ID, Code: 404, Message: "tag not found: " + name}, nil
			}
			value, err := r.ReadTag(readCtx, target.group.ID, tag.ID)
			if err != nil {
				return NorthCommandReply{ID: cmd.ID, Code: 500, Message: err.Error()}, nil
			}
			if value.Quality != QualityGood {
				message := value.Error
				if message == "" {
					message = "tag quality is not good: " + string(value.Quality)
				}
				return NorthCommandReply{ID: cmd.ID, Code: 500, Message: message}, nil
			}
			properties[name] = value.Value
		}
		return NorthCommandReply{ID: cmd.ID, Code: 0, Message: "success", Payload: properties}, nil
	case "write-property":
		writeCtx, cancel := context.WithTimeout(ctx, r.writeTimeout)
		defer cancel()
		properties, ok := cmd.Payload["properties"].(map[string]interface{})
		if !ok {
			return NorthCommandReply{ID: cmd.ID, Code: 400, Message: "invalid properties"}, nil
		}
		names := make([]string, 0, len(properties))
		for name := range properties {
			tag, exists := findTagByName(target.group.Tags, name)
			if !exists {
				return NorthCommandReply{ID: cmd.ID, Code: 404, Message: "tag not found: " + name}, nil
			}
			if tag.Access == AccessRO {
				return NorthCommandReply{ID: cmd.ID, Code: 403, Message: "tag is read-only: " + name}, nil
			}
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			tag, _ := findTagByName(target.group.Tags, name)
			value := properties[name]
			if err := r.WriteTag(writeCtx, target.group.ID, tag.ID, value); err != nil {
				return NorthCommandReply{ID: cmd.ID, Code: 500, Message: err.Error()}, nil
			}
		}
		return NorthCommandReply{ID: cmd.ID, Code: 0, Message: "success", Payload: properties}, nil
	case "invoke-function":
		functionID, _ := cmd.Payload["functionId"].(string)
		if functionID == "" {
			return NorthCommandReply{ID: cmd.ID, Code: 400, Message: "functionId is required"}, nil
		}
		connRt := target.connection()
		if connRt == nil || connRt.driver == nil {
			return NorthCommandReply{ID: cmd.ID, Code: 503, Message: "connection not running"}, nil
		}
		invoker, ok := connRt.driver.(FunctionInvoker)
		if !ok || !r.driverSupports(connRt, "function") {
			return NorthCommandReply{ID: cmd.ID, Code: 400, Message: "driver does not support function invocation"}, nil
		}
		invokeCtx, cancel := context.WithTimeout(ctx, r.writeTimeout)
		defer cancel()
		if err := connRt.acquire(invokeCtx); err != nil {
			return NorthCommandReply{ID: cmd.ID, Code: 500, Message: err.Error()}, nil
		}
		output, err := invoker.InvokeFunction(invokeCtx, functionID, cmd.Payload["inputs"])
		connRt.release()
		if err != nil {
			return NorthCommandReply{ID: cmd.ID, Code: 500, Message: err.Error()}, nil
		}
		return NorthCommandReply{
			ID:      cmd.ID,
			Code:    0,
			Message: "success",
			Payload: map[string]interface{}{"output": output},
		}, nil
	default:
		return NorthCommandReply{ID: cmd.ID, Code: 400, Message: "unsupported command: " + cmd.Type}, nil
	}
}

func findTagByName(tags []Tag, name string) (Tag, bool) {
	for _, tag := range tags {
		if tag.Name == name {
			return tag, true
		}
	}
	return Tag{}, false
}

// mergeGroupConfig 为一次读写构造点位快照，不修改 Group 内共享的 Tag.Config map。
func mergeGroupConfig(tags []Tag, groupConfig map[string]interface{}) []Tag {
	out := make([]Tag, len(tags))
	for i := range tags {
		out[i] = tags[i]
		out[i].Config = make(map[string]interface{}, len(tags[i].Config)+len(groupConfig))
		for key, value := range groupConfig {
			out[i].Config[key] = value
		}
		for key, value := range tags[i].Config {
			out[i].Config[key] = value
		}
	}
	return out
}

func toStringSlice(value interface{}) []string {
	switch values := value.(type) {
	case []string:
		return values
	case []interface{}:
		out := make([]string, 0, len(values))
		for _, value := range values {
			if text, ok := value.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

// ReadTag 主动读单个点位（供 Web API 调用）。
func (r *Runner) ReadTag(ctx context.Context, groupID, tagID string) (TagValue, error) {
	r.mu.RLock()
	gr, ok := r.groups[groupID]
	r.mu.RUnlock()
	if !ok {
		return TagValue{}, errors.New("group not running")
	}
	connRt := gr.connection()
	if connRt == nil {
		return TagValue{}, errors.New("connection not running")
	}
	reader, ok := connRt.driver.(TagReader)
	if !ok || !r.driverSupports(connRt, "read") {
		return TagValue{}, errors.New("driver does not support tag reads")
	}

	for _, t := range mergeGroupConfig(gr.group.Tags, gr.group.Config) {
		if t.ID == tagID {
			if t.Access == AccessWO {
				return TagValue{}, ErrTagWriteOnly
			}

			if err := connRt.acquire(ctx); err != nil {
				return TagValue{}, err
			}
			values, err := reader.ReadTags(ctx, []Tag{t})
			connRt.release()

			if err != nil {
				return TagValue{Quality: QualityBad, Error: err.Error()}, err
			}
			if len(values) == 0 {
				return TagValue{Quality: QualityBad, Error: "empty result"}, errors.New("empty result")
			}
			values[0].TagID = t.ID
			values[0].Name = t.Name
			r.cacheValue(groupID, values[0])
			return values[0], nil
		}
	}
	return TagValue{}, errors.New("tag not found")
}

// WriteTag 主动写单个点位（供 Web API 或北向指令调用）。
func (r *Runner) WriteTag(ctx context.Context, groupID, tagID string, value interface{}) error {
	r.mu.RLock()
	gr, ok := r.groups[groupID]
	r.mu.RUnlock()
	if !ok {
		return errors.New("group not running")
	}
	connRt := gr.connection()
	if connRt == nil {
		return errors.New("connection not running")
	}
	writer, ok := connRt.driver.(TagWriter)
	if !ok || !r.driverSupports(connRt, "write") {
		return errors.New("driver does not support tag writes")
	}

	for _, t := range mergeGroupConfig(gr.group.Tags, gr.group.Config) {
		if t.ID == tagID {
			if t.Access == AccessRO {
				return ErrTagReadOnly
			}

			if err := connRt.acquire(ctx); err != nil {
				return err
			}
			err := writer.WriteTag(ctx, t, value)
			connRt.release()

			if err != nil {
				return err
			}
			return nil
		}
	}
	return errors.New("tag not found")
}

// Status 返回所有采集组的运行状态。
func (r *Runner) Status() map[string]DriverStatus {
	r.mu.RLock()
	connections := make(map[string]*connectionRuntime, len(r.groups))
	for id, gr := range r.groups {
		connections[id] = gr.connection()
	}
	r.mu.RUnlock()
	out := map[string]DriverStatus{}
	for id, connRt := range connections {
		if connRt != nil && connRt.driver != nil {
			out[id] = connRt.driver.Status()
		}
	}
	return out
}

// ConnectionStatus 返回所有南向连接的运行状态。
func (r *Runner) ConnectionStatus() map[string]DriverStatus {
	r.mu.RLock()
	connections := make(map[string]*connectionRuntime, len(r.connections))
	for id, connRt := range r.connections {
		connections[id] = connRt
	}
	r.mu.RUnlock()
	out := map[string]DriverStatus{}
	for id, connRt := range connections {
		if connRt != nil && connRt.driver != nil {
			out[id] = connRt.driver.Status()
		}
	}
	return out
}

// groupStatus 返回单个采集组对应南向连接的实时状态。
func (r *Runner) groupStatus(groupID string) (DriverStatus, bool) {
	r.mu.RLock()
	gr := r.groups[groupID]
	r.mu.RUnlock()
	if gr == nil {
		return DriverStatus{}, false
	}
	connRt := gr.connection()
	if connRt == nil || connRt.driver == nil {
		return DriverStatus{}, false
	}
	return connRt.driver.Status(), true
}

// BrowseOPCUA 浏览指定 OPC UA 采集组的节点树。
func (r *Runner) BrowseOPCUA(ctx context.Context, groupID string, nodeId string) ([]NodeItem, error) {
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
	return browser.Browse(ctx, nodeId)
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

// Drivers 返回所有已注册南向驱动名。
func (r *Runner) Drivers() []string { return r.drivers.Names() }

// DriverDescriptors 返回全部编译期注册的南向插件描述符。
func (r *Runner) DriverDescriptors() []ExtensionDescriptor { return r.drivers.Descriptors() }

// NorthDescriptors 返回全部编译期注册的北向插件描述符。
func (r *Runner) NorthDescriptors() []ExtensionDescriptor { return r.north.Descriptors() }

// ValidateDriverConfig 校验南向驱动连接配置。
func (r *Runner) ValidateDriverConfig(name string, config map[string]interface{}) error {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return fmt.Errorf("driver not registered: %s", name)
	}
	return ValidateConfig(descriptor.ConnectionSchema, config)
}

// DefaultDriverConfig 使用南向描述符默认值补齐连接配置。
func (r *Runner) DefaultDriverConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("driver not registered: %s", name)
	}
	return ApplyConfigDefaults(descriptor.ConnectionSchema, config), nil
}

// MergeDriverSensitiveConfig 合并南向连接更新中未重新输入的密码字段。
func (r *Runner) MergeDriverSensitiveConfig(name string, incoming, existing map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("driver not registered: %s", name)
	}
	return MergeSensitiveConfig(descriptor.ConnectionSchema, incoming, existing), nil
}

// RedactDriverConfig 隐藏南向连接配置中的密码字段。
func (r *Runner) RedactDriverConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("driver not registered: %s", name)
	}
	return RedactSensitiveConfig(descriptor.ConnectionSchema, config), nil
}

// ValidateTagConfig 校验指定南向驱动的点位私有配置。
func (r *Runner) ValidateTagConfig(name string, config map[string]interface{}) error {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return fmt.Errorf("driver not registered: %s", name)
	}
	return ValidateConfig(descriptor.TagSchema, config)
}

// DefaultTagConfig 使用指定南向描述符默认值补齐点位私有配置。
func (r *Runner) DefaultTagConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("driver not registered: %s", name)
	}
	return ApplyConfigDefaults(descriptor.TagSchema, config), nil
}

// ValidateGroupConfig 校验指定南向插件的采集组配置。
func (r *Runner) ValidateGroupConfig(name string, config map[string]interface{}) error {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return fmt.Errorf("driver not registered: %s", name)
	}
	return ValidateConfig(descriptor.ConfigSchema, config)
}

// DefaultGroupConfig 使用南向描述符默认值补齐采集组配置。
func (r *Runner) DefaultGroupConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("driver not registered: %s", name)
	}
	return ApplyConfigDefaults(descriptor.ConfigSchema, config), nil
}

// ValidateNorthConfig 校验北向应用配置。
func (r *Runner) ValidateNorthConfig(name string, config map[string]interface{}) error {
	descriptor, ok := r.north.Descriptor(name)
	if !ok {
		return fmt.Errorf("north app not registered: %s", name)
	}
	return ValidateConfig(descriptor.ConfigSchema, config)
}

// DefaultNorthConfig 使用北向描述符默认值补齐应用配置。
func (r *Runner) DefaultNorthConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.north.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("north app not registered: %s", name)
	}
	return ApplyConfigDefaults(descriptor.ConfigSchema, config), nil
}

// MergeNorthSensitiveConfig 合并北向应用更新中未重新输入的密码字段。
func (r *Runner) MergeNorthSensitiveConfig(name string, incoming, existing map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.north.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("north app not registered: %s", name)
	}
	return MergeSensitiveConfig(descriptor.ConfigSchema, incoming, existing), nil
}

// RedactNorthConfig 隐藏北向应用配置中的密码字段。
func (r *Runner) RedactNorthConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.north.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("north app not registered: %s", name)
	}
	return RedactSensitiveConfig(descriptor.ConfigSchema, config), nil
}

// Store 返回 Runner 使用的 Store（供 Web handler 直接操作 NorthApp）。
func (r *Runner) Store() Store { return r.store }

// NorthApps 返回所有已注册北向应用类型（注册表里的）。
func (r *Runner) NorthApps() []string { return r.north.Names() }

// NorthAppStatus 返回所有运行中的北向应用（实例 ID + 名称）。
type NorthAppStatus struct {
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	Type      string           `json:"type"`
	Enabled   bool             `json:"enabled"`
	Running   bool             `json:"running"`
	Connected bool             `json:"connected"` // MQTT 连接是否真实可用
	LastError string           `json:"lastError,omitempty"`
	Stats     map[string]int64 `json:"stats,omitempty"`
}

// ListNorthAppStatus 返回北向应用运行状态列表。
func (r *Runner) ListNorthAppStatus(ctx context.Context) ([]NorthAppStatus, error) {
	apps, err := r.store.ListNorthApps(ctx)
	if err != nil {
		return nil, err
	}
	r.mu.RLock()
	runtimes := make(map[string]*northAppRuntime, len(r.northApps))
	for id, runtime := range r.northApps {
		runtimes[id] = runtime
	}
	r.mu.RUnlock()
	out := make([]NorthAppStatus, 0, len(apps))
	for _, a := range apps {
		nr, running := runtimes[a.ID]
		st := NorthAppStatus{
			ID:      a.ID,
			Name:    a.Name,
			Type:    a.Type,
			Enabled: a.Enabled,
			Running: running && nr != nil && nr.handler != nil,
		}
		if st.Running {
			// NorthStateReporter 是可选能力；未实现时以“实例已运行”作为连通状态，
			// 避免符合最小 NorthMessageHandler 契约的插件被错误标记为故障。
			st.Connected = true
			if stater, ok := nr.handler.(NorthStateReporter); ok {
				s := stater.State()
				if s != nil {
					st.Connected = s.Connected
					st.LastError = s.LastError
					st.Stats = s.Stats
				}
			}
		}
		out = append(out, st)
	}
	return out, nil
}

// GroupNames 返回当前在运行的所有采集组 ID。
func (r *Runner) GroupNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.groups))
	for id := range r.groups {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// GroupInfo 返回在运行的采集组 ID 与名称。
type GroupInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// GroupInfoList 返回当前所有运行中的采集组 ID 和名称。
func (r *Runner) GroupInfoList() []GroupInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]GroupInfo, 0, len(r.groups))
	for _, gr := range r.groups {
		out = append(out, GroupInfo{ID: gr.group.ID, Name: gr.group.Name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// LastValues 返回某个采集组的最近一次采集值。
func (r *Runner) LastValues(groupID string) map[string]TagValue {
	r.lastValsMu.RLock()
	defer r.lastValsMu.RUnlock()
	m, ok := r.lastVals[groupID]
	if !ok {
		return map[string]TagValue{}
	}
	out := make(map[string]TagValue, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (r *Runner) cacheValue(groupID string, v TagValue) {
	r.updateCachedValue(groupID, v)
}

func (r *Runner) updateCachedValue(groupID string, v TagValue) bool {
	r.lastValsMu.Lock()
	defer r.lastValsMu.Unlock()
	if r.lastVals[groupID] == nil {
		r.lastVals[groupID] = map[string]TagValue{}
	}
	old, exists := r.lastVals[groupID][v.TagID]
	r.lastVals[groupID][v.TagID] = v
	return !exists || !equalValue(old, v)
}

func equalValue(a, b TagValue) bool {
	return reflect.DeepEqual(a.Value, b.Value) && a.Quality == b.Quality && a.Error == b.Error
}

func valuesToMap(values []TagValue) map[string]interface{} {
	out := map[string]interface{}{}
	for _, v := range values {
		out[v.Name] = v.Value
	}
	return out
}

func reportableValues(values []TagValue) []TagValue {
	out := make([]TagValue, 0, len(values))
	for _, v := range values {
		if v.Quality == QualityGood {
			out = append(out, v)
		}
	}
	return out
}

func toTagSlice(tags []*Tag) []Tag {
	out := make([]Tag, len(tags))
	for i, t := range tags {
		out[i] = *t
	}
	return out
}

// StartTime 返回边缘网关服务启动时间。
func (r *Runner) StartTime() time.Time {
	return r.startTime
}
