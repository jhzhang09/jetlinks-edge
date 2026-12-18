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

// BindingLoader 是可选的 Store 扩展，用于在运行时按 groupId 加载多对多绑定关系及私有配置。
type BindingLoader interface {
	ListBindings(ctx context.Context, groupID, northAppID string) ([]GroupNorthAppBinding, error)
}

// Runner 是边缘网关运行时核心：
//   - 协调南向物理连接生命周期、北向共享投递实例（含磁盘队列）以及采集组调度
//   - 通过 Pipeline 完成工程量缩放、偏置、精度修约、值映射与死区滤波
//   - 通过 EventBus group.data.# 广播标准化样本供北向、告警、规则引擎和 SSE 消费
type Runner struct {
	drivers *DriverRegistry
	north   *NorthRegistry
	store   Store

	mu          sync.RWMutex
	lifecycleMu sync.Mutex
	northCallMu sync.RWMutex

	groups      map[string]*groupRuntime
	lastVals    map[string]map[string]TagValue // 与 valueCache 共享底层 map
	valueCache  *ValueCache
	pipeline    *Pipeline
	tracer      *PacketTracerHub
	connections map[string]*connectionRuntime
	northApps   map[string]*northAppRuntime

	eventBus         *EventBus
	northRouterUnsub func()
	northRouterWG    sync.WaitGroup

	bgCtx    context.Context
	bgCancel context.CancelFunc

	readTimeout    time.Duration
	writeTimeout   time.Duration
	reconnectDelay time.Duration
	queueDir       string
	maxQueueBytes  int64
	collectSem     chan struct{}
	startTime      time.Time
}

// EventBus 返回进程内事件总线实例。
func (r *Runner) EventBus() *EventBus { return r.eventBus }

// EventBusDropped 返回进程内事件总线的累计丢弃数。
func (r *Runner) EventBusDropped() uint64 { return r.eventBus.Dropped() }

// Pipeline 返回核心数据标准化流水线。
func (r *Runner) Pipeline() *Pipeline { return r.pipeline }

// Tracer 返回南向原始协议抓包中心。
func (r *Runner) Tracer() *PacketTracerHub { return r.tracer }

// ValueCache 返回最新点位值缓存。
func (r *Runner) ValueCache() *ValueCache { return r.valueCache }

// Ready 表示运行时已经启动且尚未进入停止状态。
func (r *Runner) Ready() bool {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	return r.bgCancel != nil
}

// RunnerOptions 配置采集调度器的并发、超时、持久化队列和抓包参数。
type RunnerOptions struct {
	MaxConcurrency  int
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	ReconnectDelay  time.Duration
	QueueDir        string
	MaxQueueBytes   int64
	PacketTraceSize int
}

type northAppRuntime struct {
	app     *NorthApp
	handler NorthMessageHandler
	cancel  context.CancelFunc
}

type connectionRuntime struct {
	conn   *Connection
	driver DriverLifecycle
	cancel context.CancelFunc
	ioOnce sync.Once
	ioSem  chan struct{}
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

type groupRuntime struct {
	mu      sync.RWMutex
	group   *Group
	connRt  *connectionRuntime
	norths  []NorthMessageHandler
	cancel  context.CancelFunc
	unsub   func()
	lastRun time.Time
	wg      sync.WaitGroup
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
		MaxConcurrency:  100,
		ReadTimeout:     3 * time.Second,
		WriteTimeout:    3 * time.Second,
		ReconnectDelay:  5 * time.Second,
		PacketTraceSize: defaultPacketTraceSize,
	}
	if len(options) > 0 {
		o := options[0]
		if o.MaxConcurrency > 0 {
			opts.MaxConcurrency = o.MaxConcurrency
		}
		if o.ReadTimeout > 0 {
			opts.ReadTimeout = o.ReadTimeout
		}
		if o.WriteTimeout > 0 {
			opts.WriteTimeout = o.WriteTimeout
		}
		if o.ReconnectDelay > 0 {
			opts.ReconnectDelay = o.ReconnectDelay
		}
		if o.QueueDir != "" {
			opts.QueueDir = o.QueueDir
		}
		if o.MaxQueueBytes > 0 {
			opts.MaxQueueBytes = o.MaxQueueBytes
		}
		if o.PacketTraceSize > 0 {
			opts.PacketTraceSize = o.PacketTraceSize
		}
	}
	lastVals := map[string]map[string]TagValue{}
	return &Runner{
		drivers:        drivers,
		north:          north,
		store:          store,
		groups:         map[string]*groupRuntime{},
		lastVals:       lastVals,
		valueCache:     newValueCacheFromMap(lastVals),
		pipeline:       NewPipeline(),
		tracer:         NewPacketTracerHub(opts.PacketTraceSize),
		connections:    map[string]*connectionRuntime{},
		northApps:      map[string]*northAppRuntime{},
		eventBus:       NewEventBus(),
		readTimeout:    opts.ReadTimeout,
		writeTimeout:   opts.WriteTimeout,
		reconnectDelay: opts.ReconnectDelay,
		queueDir:       opts.QueueDir,
		maxQueueBytes:  opts.MaxQueueBytes,
		collectSem:     make(chan struct{}, opts.MaxConcurrency),
		startTime:      time.Now(),
	}
}

// Start 初始化北向应用池、中央路由、南向连接与采集组运行时。
func (r *Runner) Start(ctx context.Context) error {
	bgCtx, cancel := context.WithCancel(context.Background())
	r.lifecycleMu.Lock()
	r.bgCtx = bgCtx
	r.bgCancel = cancel
	r.lifecycleMu.Unlock()

	r.startNorthRouter(bgCtx)

	if err := r.initNorthApps(bgCtx); err != nil {
		r.Stop()
		return fmt.Errorf("init north apps: %w", err)
	}
	if err := r.initConnections(bgCtx); err != nil {
		r.Stop()
		return fmt.Errorf("init connections: %w", err)
	}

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

// Stop 优雅停止所有采集组、路由协程、南向连接及北向实例。
func (r *Runner) Stop() {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	if r.bgCancel != nil {
		r.bgCancel()
	}
	r.bgCancel = nil
	r.bgCtx = nil

	r.mu.Lock()
	routerUnsub := r.northRouterUnsub
	r.northRouterUnsub = nil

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

	if routerUnsub != nil {
		routerUnsub()
	}
	r.northRouterWG.Wait()

	for _, gr := range groups {
		gr.cancel()
		if gr.unsub != nil {
			gr.unsub()
		}
	}
	for _, gr := range groups {
		gr.wg.Wait()
		if connRt := gr.connection(); connRt != nil && connRt.driver != nil {
			if syncer, ok := connRt.driver.(GroupSyncer); ok {
				_ = syncer.RemoveGroup(context.Background(), gr.group.ID)
			}
		}
		r.deregisterGroupFromNorths(gr.group, gr.northHandlers())
	}
	for _, connRt := range connections {
		closeConnection(connRt)
	}
	for _, app := range northApps {
		closeNorthApp(app)
	}
}

// Reload 重新加载某个采集组（用于 Web API 触发的热更新）。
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
		old.wg.Wait()
		if oldConn := old.connection(); oldConn != nil && oldConn.driver != nil {
			if syncer, ok := oldConn.driver.(GroupSyncer); ok {
				_ = syncer.RemoveGroup(context.Background(), groupID)
			}
		}
	}

	if g == nil || !g.Enabled {
		if hadOld {
			r.deregisterGroupFromNorths(old.group, old.northHandlers())
			r.mu.Lock()
			delete(r.groups, groupID)
			r.mu.Unlock()
			r.valueCache.DeleteGroup(groupID)
			r.pipeline.ResetGroup(groupID)
		}
		return nil
	}
	if r.bgCancel == nil {
		return fmt.Errorf("runner not started")
	}

	if hadOld &&
		old.group.NorthAppID == g.NorthAppID &&
		old.group.Device.ProductID == g.Device.ProductID &&
		old.group.Device.DeviceID == g.Device.DeviceID &&
		reflect.DeepEqual(old.group.Bindings, g.Bindings) {
		// 设备身份与绑定未变：复用订阅
	} else if hadOld {
		r.deregisterGroupFromNorths(old.group, old.northHandlers())
	}

	if hadOld {
		r.mu.Lock()
		delete(r.groups, groupID)
		r.mu.Unlock()
		r.valueCache.DeleteGroup(groupID)
		r.pipeline.ResetGroup(groupID)
	}
	return r.startPreparedGroup(r.bgCtx, g, preparedConnection)
}

// ReconcileExtensionTypes 使外部插件注册表变化立即反映到现有运行时。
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

func (r *Runner) startGroup(ctx context.Context, g *Group) error {
	connRt, err := r.prepareGroup(ctx, g)
	if err != nil {
		return err
	}
	return r.startPreparedGroup(ctx, g, connRt)
}

func (r *Runner) prepareGroup(ctx context.Context, g *Group) (*connectionRuntime, error) {
	if err := g.UnmarshalConfig(); err != nil {
		return nil, err
	}
	g.Interval = time.Duration(g.IntervalMs) * time.Millisecond
	if g.Interval <= 0 {
		g.Interval = time.Second
	}
	if loader, ok := r.store.(BindingLoader); ok && len(g.Bindings) == 0 {
		if bindings, err := loader.ListBindings(ctx, g.ID, ""); err == nil && len(bindings) > 0 {
			g.Bindings = bindings
		}
	}

	r.mu.RLock()
	connRt, connExists := r.connections[g.ConnectionID]
	r.mu.RUnlock()
	if !connExists || connRt == nil {
		return nil, fmt.Errorf("group %s references a non-running connection: %s", g.ID, g.ConnectionID)
	}
	if g.Driver == "" && connRt.conn != nil {
		g.Driver = connRt.conn.Driver
	}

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

	r.mu.Lock()
	gr.setNorthHandlers(r.lookupNorthsLocked(g.NorthAppID))
	r.mu.Unlock()

	r.registerGroupToNorths(g)

	if connRt != nil && connRt.driver != nil {
		if syncer, ok := connRt.driver.(GroupSyncer); ok {
			if err := syncer.SyncGroup(grpCtx, g, toTagPtrSlice(g.Tags)); err != nil {
				zap.L().Warn("driver SyncGroup failed",
					zap.String("groupId", g.ID),
					zap.String("connectionId", g.ConnectionID),
					zap.Error(err))
			}
		}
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

func (r *Runner) runGroup(ctx context.Context, gr *groupRuntime) {
	g := gr.group
	if strings.EqualFold(g.Mode, "subscribe") {
		zap.L().Info("group started in subscribe mode",
			zap.String("groupId", g.ID),
			zap.String("connectionId", g.ConnectionID))
		<-ctx.Done()
		zap.L().Info("group subscribe stopped", zap.String("groupId", g.ID))
		return
	}

	zap.L().Info("group collection started",
		zap.String("groupId", g.ID),
		zap.String("connectionId", g.ConnectionID),
		zap.Duration("interval", g.Interval))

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

func (r *Runner) collectOnce(ctx context.Context, gr *groupRuntime) {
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

	tags := mergeGroupConfig(g.Tags, g.Config)
	reader, ok := connRt.driver.(TagReader)
	if !ok || !r.driverSupports(connRt, "polling") {
		zap.L().Warn("group collect skipped: driver does not support polling",
			zap.String("groupId", g.ID), zap.String("connectionId", connRt.conn.ID))
		return
	}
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
	r.publishGroupValues(gr, values, time.Now(), err)
}

func (r *Runner) publishGroupValues(gr *groupRuntime, values []TagValue, now time.Time, readErr error) {
	g := gr.group
	tagByID := make(map[string]Tag, len(g.Tags))
	for _, t := range g.Tags {
		tagByID[t.ID] = t
	}

	transformed := make([]TagValue, len(values))
	reportVals := make([]TagValue, 0, len(values))
	changes := make([]TagValue, 0, len(values))

	for i, v := range values {
		var tag Tag
		if i < len(g.Tags) && (v.TagID == "" || v.TagID == g.Tags[i].ID) {
			tag = g.Tags[i]
		} else if found, ok := tagByID[v.TagID]; ok {
			tag = found
		} else {
			tag = Tag{ID: v.TagID, Name: v.Name}
		}

		if v.TagID == "" {
			v.TagID = tag.ID
		}
		if v.Name == "" {
			v.Name = tag.Name
		}
		if v.Time.IsZero() {
			v.Time = now
		}
		if readErr != nil {
			v.Quality = QualityBad
			v.Error = readErr.Error()
		} else if v.Quality == "" {
			v.Quality = QualityGood
		}

		tv, shouldReport := r.pipeline.TransformRead(g.ID, tag, v)
		transformed[i] = tv
		if shouldReport && tv.Quality == QualityGood {
			reportVals = append(reportVals, tv)
		}
		if r.updateCachedValue(g.ID, tv) {
			changes = append(changes, tv)
		}
	}

	gr.setLastRun(now)

	batch := SampleBatch{
		GroupID:      g.ID,
		ConnectionID: g.ConnectionID,
		Driver:       g.Driver,
		GroupName:    g.Name,
		Device:       g.Device,
		Bindings:     resolveGroupBindings(g),
		Values:       transformed,
		ReportValues: reportVals,
		Changes:      changes,
		Timestamp:    now,
	}
	r.eventBus.Publish("group/data/"+g.ID, Event{
		Topic:     "group/data/" + g.ID,
		Type:      "batch",
		Timestamp: now,
		Payload:   batch,
	})

	if len(reportVals) == 0 {
		return
	}
	reportChanges := reportableValues(changes)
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
				"properties": valuesToMap(reportVals),
				"changes":    valuesToMap(reportChanges),
			},
		},
	})
}

// Status 返回所有采集组对应南向连接的运行状态。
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

// Drivers 返回所有已注册南向驱动名。
func (r *Runner) Drivers() []string { return r.drivers.Names() }

// DriverDescriptors 返回全部编译期注册的南向插件描述符。
func (r *Runner) DriverDescriptors() []ExtensionDescriptor { return r.drivers.Descriptors() }

// NorthDescriptors 返回全部编译期注册的北向插件描述符。
func (r *Runner) NorthDescriptors() []ExtensionDescriptor { return r.north.Descriptors() }

func (r *Runner) ValidateDriverConfig(name string, config map[string]interface{}) error {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return fmt.Errorf("driver not registered: %s", name)
	}
	return ValidateConfig(descriptor.ConnectionSchema, config)
}

func (r *Runner) DefaultDriverConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("driver not registered: %s", name)
	}
	return ApplyConfigDefaults(descriptor.ConnectionSchema, config), nil
}

func (r *Runner) MergeDriverSensitiveConfig(name string, incoming, existing map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("driver not registered: %s", name)
	}
	return MergeSensitiveConfig(descriptor.ConnectionSchema, incoming, existing), nil
}

func (r *Runner) RedactDriverConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("driver not registered: %s", name)
	}
	return RedactSensitiveConfig(descriptor.ConnectionSchema, config), nil
}

func (r *Runner) ValidateTagConfig(name string, config map[string]interface{}) error {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return fmt.Errorf("driver not registered: %s", name)
	}
	return ValidateConfig(descriptor.TagSchema, config)
}

func (r *Runner) DefaultTagConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("driver not registered: %s", name)
	}
	return ApplyConfigDefaults(descriptor.TagSchema, config), nil
}

func (r *Runner) ValidateGroupConfig(name string, config map[string]interface{}) error {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return fmt.Errorf("driver not registered: %s", name)
	}
	return ValidateConfig(descriptor.ConfigSchema, config)
}

func (r *Runner) DefaultGroupConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.drivers.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("driver not registered: %s", name)
	}
	return ApplyConfigDefaults(descriptor.ConfigSchema, config), nil
}

func (r *Runner) ValidateNorthConfig(name string, config map[string]interface{}) error {
	descriptor, ok := r.north.Descriptor(name)
	if !ok {
		return fmt.Errorf("north app not registered: %s", name)
	}
	return ValidateConfig(descriptor.ConfigSchema, config)
}

func (r *Runner) DefaultNorthConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.north.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("north app not registered: %s", name)
	}
	return ApplyConfigDefaults(descriptor.ConfigSchema, config), nil
}

func (r *Runner) MergeNorthSensitiveConfig(name string, incoming, existing map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.north.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("north app not registered: %s", name)
	}
	return MergeSensitiveConfig(descriptor.ConfigSchema, incoming, existing), nil
}

func (r *Runner) RedactNorthConfig(name string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.north.Descriptor(name)
	if !ok {
		return nil, fmt.Errorf("north app not registered: %s", name)
	}
	return RedactSensitiveConfig(descriptor.ConfigSchema, config), nil
}

// ValidateNorthBindingConfig 校验采集组绑定到指定北向应用类型的每绑定配置。
func (r *Runner) ValidateNorthBindingConfig(northType string, config map[string]interface{}) error {
	descriptor, ok := r.north.Descriptor(northType)
	if !ok {
		return fmt.Errorf("north app not registered: %s", northType)
	}
	return ValidateConfig(descriptor.BindingSchema, config)
}

// DefaultNorthBindingConfig 补齐北向绑定的默认字段。
func (r *Runner) DefaultNorthBindingConfig(northType string, config map[string]interface{}) (map[string]interface{}, error) {
	descriptor, ok := r.north.Descriptor(northType)
	if !ok {
		return nil, fmt.Errorf("north app not registered: %s", northType)
	}
	return ApplyConfigDefaults(descriptor.BindingSchema, config), nil
}

// Store 返回 Runner 使用的 Store。
func (r *Runner) Store() Store { return r.store }

// NorthApps 返回所有已注册北向应用类型。
func (r *Runner) NorthApps() []string { return r.north.Names() }

// NorthAppStatus 返回北向应用运行状态视图。
type NorthAppStatus struct {
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	Type      string           `json:"type"`
	Enabled   bool             `json:"enabled"`
	Running   bool             `json:"running"`
	Connected bool             `json:"connected"`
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
	return r.valueCache.GetGroupValues(groupID)
}

func (r *Runner) cacheValue(groupID string, v TagValue) {
	r.valueCache.Update(groupID, v)
}

func (r *Runner) updateCachedValue(groupID string, v TagValue) bool {
	return r.valueCache.Update(groupID, v)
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

func toTagPtrSlice(tags []Tag) []*Tag {
	out := make([]*Tag, len(tags))
	for i := range tags {
		t := tags[i]
		out[i] = &t
	}
	return out
}

// StartTime 返回边缘网关服务启动时间。
func (r *Runner) StartTime() time.Time {
	return r.startTime
}
