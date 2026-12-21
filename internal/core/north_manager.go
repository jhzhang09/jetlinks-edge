package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.uber.org/zap"
)

func (r *Runner) startNorthRouter(ctx context.Context) {
	ch, unsub := r.eventBus.Subscribe("group/data/#", 512)
	r.mu.Lock()
	r.northRouterUnsub = unsub
	r.mu.Unlock()

	r.northRouterWG.Add(1)
	go func() {
		defer r.northRouterWG.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				batch, ok := ev.Payload.(SampleBatch)
				if !ok {
					continue
				}
				r.forwardBatchToNorths(ctx, batch)
			}
		}
	}()
}

func (r *Runner) forwardBatchToNorths(ctx context.Context, batch SampleBatch) {
	if len(batch.Values) == 0 && len(batch.ReportValues) == 0 {
		return
	}
	reportValues := batch.ReportValues
	if reportValues == nil {
		reportValues = reportableValues(batch.Values)
	}
	if len(reportValues) == 0 {
		return
	}
	propsMap := valuesToMap(reportValues)
	changesMap := valuesToMap(reportableValues(batch.Changes))

	targets := r.lookupNorthTargetsForBatch(batch)
	if len(targets) == 0 {
		return
	}

	r.northCallMu.RLock()
	defer r.northCallMu.RUnlock()
	for _, target := range targets {
		if target.handler == nil {
			continue
		}
		prodID := batch.Device.ProductID
		devID := batch.Device.DeviceID
		if target.binding.Config != nil {
			if p, _ := target.binding.Config["productId"].(string); p != "" {
				prodID = p
			}
			if d, _ := target.binding.Config["deviceId"].(string); d != "" {
				devID = d
			}
		}
		msg := NorthMessage{
			GroupID:       batch.GroupID,
			ProductID:     prodID,
			DeviceID:      devID,
			Type:          "property-report",
			Timestamp:     batch.Timestamp,
			BindingConfig: target.binding.Config,
			Payload: map[string]interface{}{
				"properties": propsMap,
				"changes":    changesMap,
			},
		}
		if err := target.handler.OnMessage(ctx, msg); err != nil {
			zap.L().Warn("north router OnMessage failed",
				zap.String("groupId", batch.GroupID),
				zap.String("northAppId", target.appID),
				zap.Error(err))
		}
	}
}

// EmitGroupEvent 向采集组绑定的所有运行中北向应用转发一条结构化事件消息（Type="event"）。
func (r *Runner) EmitGroupEvent(ctx context.Context, groupID, eventID string, data map[string]interface{}) int {
	if r == nil || groupID == "" {
		return 0
	}
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		eventID = "rule-event"
	}

	r.mu.RLock()
	gr, ok := r.groups[groupID]
	if !ok || gr == nil || gr.group == nil {
		r.mu.RUnlock()
		return 0
	}
	g := gr.group
	bindings := resolveGroupBindings(g)
	targets := make([]northDeliveryTarget, 0, len(bindings))
	for _, b := range bindings {
		nr, exists := r.northApps[b.NorthAppID]
		if !exists || nr == nil || nr.handler == nil {
			continue
		}
		targets = append(targets, northDeliveryTarget{
			appID:   b.NorthAppID,
			handler: nr.handler,
			binding: b,
		})
	}
	dev := g.Device
	r.mu.RUnlock()

	if len(targets) == 0 {
		return 0
	}

	now := time.Now()
	payloadData := data
	if payloadData == nil {
		payloadData = map[string]interface{}{}
	}

	r.northCallMu.RLock()
	defer r.northCallMu.RUnlock()
	sent := 0
	for _, target := range targets {
		prodID := dev.ProductID
		devID := dev.DeviceID
		if target.binding.Config != nil {
			if p, _ := target.binding.Config["productId"].(string); p != "" {
				prodID = p
			}
			if d, _ := target.binding.Config["deviceId"].(string); d != "" {
				devID = d
			}
		}
		msg := NorthMessage{
			GroupID:       groupID,
			ProductID:     prodID,
			DeviceID:      devID,
			Type:          "event",
			Timestamp:     now,
			BindingConfig: target.binding.Config,
			Payload: map[string]interface{}{
				"event": eventID,
				"data":  payloadData,
			},
		}
		if err := target.handler.OnMessage(ctx, msg); err != nil {
			zap.L().Warn("north emit event failed",
				zap.String("groupId", groupID),
				zap.String("northAppId", target.appID),
				zap.String("eventId", eventID),
				zap.Error(err))
			continue
		}
		sent++
	}
	return sent
}

type northDeliveryTarget struct {
	appID   string
	handler NorthMessageHandler
	binding GroupNorthAppBinding
}

func (r *Runner) lookupNorthTargetsForBatch(batch SampleBatch) []northDeliveryTarget {
	r.mu.RLock()
	defer r.mu.RUnlock()

	bindings := batch.Bindings
	if gr, ok := r.groups[batch.GroupID]; ok && gr.group != nil {
		if live := resolveGroupBindings(gr.group); len(live) > 0 {
			bindings = live
		}
	}
	if len(bindings) == 0 {
		return nil
	}

	out := make([]northDeliveryTarget, 0, len(bindings))
	for _, b := range bindings {
		nr, ok := r.northApps[b.NorthAppID]
		if !ok || nr == nil || nr.handler == nil {
			continue
		}
		out = append(out, northDeliveryTarget{
			appID:   b.NorthAppID,
			handler: nr.handler,
			binding: b,
		})
	}
	return out
}

func resolveGroupBindings(g *Group) []GroupNorthAppBinding {
	if g == nil {
		return nil
	}
	if len(g.Bindings) > 0 {
		out := make([]GroupNorthAppBinding, len(g.Bindings))
		copy(out, g.Bindings)
		return out
	}
	if g.NorthAppID == "" {
		return nil
	}
	parts := strings.Split(g.NorthAppID, ",")
	out := make([]GroupNorthAppBinding, 0, len(parts))
	seen := map[string]struct{}{}
	for _, p := range parts {
		id := strings.TrimSpace(p)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		var cfg map[string]interface{}
		if g.Device.ProductID != "" || g.Device.DeviceID != "" {
			cfg = map[string]interface{}{
				"productId": g.Device.ProductID,
				"deviceId":  g.Device.DeviceID,
			}
		}
		out = append(out, GroupNorthAppBinding{
			GroupID:    g.ID,
			NorthAppID: id,
			Config:     cfg,
		})
	}
	return out
}

func findGroupBinding(g *Group, appID string) (GroupNorthAppBinding, bool) {
	for _, b := range resolveGroupBindings(g) {
		if b.NorthAppID == appID {
			return b, true
		}
	}
	return GroupNorthAppBinding{}, false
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

	// 先把上报接到新的内存队列，再关旧实例释放同一个 SQLite 文件。
	// 两个消费者不能同时读一份队列；关旧库之前若没有接收方，热更新窗口里的上报会丢掉。
	buffered := newBufferedQueuedNorth(appCtx, handler)
	if old != nil {
		if previous, ok := old.handler.(*queuedNorth); ok {
			previous.SetHandover(buffered.OnMessage)
		}
	}

	r.mu.Lock()
	groups := boundGroupsLocked(r, app.ID)
	r.northApps[app.ID] = &northAppRuntime{
		app:     app,
		handler: buffered,
		cancel:  cancel,
	}
	for _, gr := range r.groups {
		if _, bound := findGroupBinding(gr.group, app.ID); bound {
			gr.setNorthHandlers(r.lookupNorthsLocked(gr.group.NorthAppID))
		}
	}
	r.mu.Unlock()

	r.northCallMu.Lock()
	if old != nil {
		for _, group := range groups {
			r.deregisterSingleGroupNorth(group, old.handler, app.ID)
		}
	}
	for _, group := range groups {
		r.registerSingleGroupNorth(group, buffered, app.ID)
	}
	r.northCallMu.Unlock()

	if old != nil {
		closeNorthApp(old)
	}

	var dq *DiskQueue
	if r.queueDir != "" {
		dbPath, legacy := queueFileForApp(r.queueDir, app.ID)
		if legacy != "" {
			zap.L().Warn("north disk queue id is not a safe filename; leaving legacy queue unread",
				zap.String("northAppId", app.ID),
				zap.String("legacy", legacy),
				zap.String("path", dbPath))
		}
		opened, openErr := OpenDiskQueue(dbPath, r.maxQueueBytes)
		if openErr != nil {
			zap.L().Warn("open north disk queue failed; falling back to in-memory queue",
				zap.String("northAppId", app.ID),
				zap.String("path", dbPath),
				zap.Error(openErr))
		} else {
			dq = opened
		}
	}
	buffered.startDelivery(dq)
	zap.L().Info("north app started",
		zap.String("northAppId", app.ID),
		zap.String("type", app.Type),
		zap.String("name", app.Name))
	return nil
}

func (r *Runner) registerSingleGroupNorth(g *Group, handler NorthMessageHandler, appID string) {
	if g == nil || handler == nil {
		return
	}
	if binding, ok := findGroupBinding(g, appID); ok {
		if aware, ok := handler.(BindingAwareNorth); ok {
			aware.RegisterBinding(g, binding)
			return
		}
	}
	if reg, ok := handler.(NorthGroupBinder); ok {
		if !reg.RegisterGroup(g) {
			zap.L().Warn("group register to north failed (missing productId/deviceId)",
				zap.String("groupId", g.ID), zap.String("northAppId", appID))
		}
	}
}

func (r *Runner) deregisterSingleGroupNorth(g *Group, handler NorthMessageHandler, appID string) {
	if g == nil || handler == nil {
		return
	}
	if binding, ok := findGroupBinding(g, appID); ok {
		if aware, ok := handler.(BindingAwareNorth); ok {
			aware.DeregisterBinding(g, binding)
			return
		}
	}
	if reg, ok := handler.(NorthGroupBinder); ok {
		reg.DeregisterGroup(g)
	}
}

func (r *Runner) registerGroupToNorths(g *Group) {
	bindings := resolveGroupBindings(g)
	if len(bindings) == 0 {
		return
	}
	r.mu.RLock()
	targets := make([]northDeliveryTarget, 0, len(bindings))
	for _, b := range bindings {
		if nr, ok := r.northApps[b.NorthAppID]; ok && nr.handler != nil {
			targets = append(targets, northDeliveryTarget{appID: b.NorthAppID, handler: nr.handler, binding: b})
		}
	}
	r.mu.RUnlock()

	for _, t := range targets {
		if aware, ok := t.handler.(BindingAwareNorth); ok {
			aware.RegisterBinding(g, t.binding)
		} else if reg, ok := t.handler.(NorthGroupBinder); ok {
			if !reg.RegisterGroup(g) {
				zap.L().Warn("group register to north failed (missing productId/deviceId)",
					zap.String("groupId", g.ID), zap.String("northAppId", t.appID))
			}
		}
	}
}

func (r *Runner) deregisterGroupFromNorths(g *Group, handlers []NorthMessageHandler) {
	if g == nil {
		return
	}
	bindings := resolveGroupBindings(g)
	for i, north := range handlers {
		if north == nil {
			continue
		}
		if i < len(bindings) {
			if aware, ok := north.(BindingAwareNorth); ok {
				aware.DeregisterBinding(g, bindings[i])
				continue
			}
		}
		if reg, ok := north.(NorthGroupBinder); ok {
			reg.DeregisterGroup(g)
		}
	}
}

// ReloadNorthApp 重新加载单个北向应用（用于 API 触发）。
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
	return r.startNorthApp(r.bgCtx, app)
}

func northConnected(handler NorthMessageHandler) bool {
	reporter, ok := handler.(NorthStateReporter)
	if !ok {
		return true
	}
	state := reporter.State()
	return state != nil && state.Connected
}

func (r *Runner) deleteNorthApp(appID string, detach bool) error {
	r.mu.Lock()
	old := r.northApps[appID]
	groups := make([]*Group, 0)
	delete(r.northApps, appID)
	for _, gr := range r.groups {
		if _, bound := findGroupBinding(gr.group, appID); bound {
			groups = append(groups, gr.group)
			if detach {
				gr.group.NorthAppID = RemoveNorthAppID(gr.group.NorthAppID, appID)
				filtered := gr.group.Bindings[:0]
				for _, b := range gr.group.Bindings {
					if b.NorthAppID != appID {
						filtered = append(filtered, b)
					}
				}
				gr.group.Bindings = filtered
			}
			gr.setNorthHandlers(r.lookupNorthsLocked(gr.group.NorthAppID))
		}
	}
	r.mu.Unlock()
	r.northCallMu.Lock()
	defer r.northCallMu.Unlock()
	if old != nil {
		for _, group := range groups {
			r.deregisterSingleGroupNorth(group, old.handler, appID)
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

func boundGroupsLocked(r *Runner, appID string) []*Group {
	groups := make([]*Group, 0)
	for _, gr := range r.groups {
		if gr == nil || gr.group == nil {
			continue
		}
		if _, bound := findGroupBinding(gr.group, appID); bound {
			groups = append(groups, gr.group)
		}
	}
	return groups
}

func sanitizeQueueFilename(id string) string {
	var b strings.Builder
	for _, ch := range id {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			b.WriteRune(ch)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "north"
	}
	return b.String()
}

// queueFileForApp 在应用 ID 本身可作为文件名时保持 "<id>.db"，避免升级后找不到旧队列。
// ID 含有会被替换的字符时改用哈希文件名。不打开旧的替换名文件，因为 plant.1 和 plant_1 会撞成同一个名字。
// 若该旧文件还在，返回它的路径供调用方打日志；队列数据留在原地，不自动迁移。
func queueFileForApp(dir, id string) (path, legacy string) {
	safe := sanitizeQueueFilename(id)
	if id != "" && safe == id {
		return filepath.Join(dir, id+".db"), ""
	}
	sum := sha256.Sum256([]byte(id))
	path = filepath.Join(dir, hex.EncodeToString(sum[:16])+".db")
	legacyPath := filepath.Join(dir, safe+".db")
	info, err := os.Stat(legacyPath)
	if err == nil && !info.IsDir() {
		legacy = legacyPath
	}
	return path, legacy
}

// InspectNorthAppQueue 返回指定北向应用的内存与磁盘队列快照（支持已停用的离线队列文件只读探测）。
func (r *Runner) InspectNorthAppQueue(ctx context.Context, appID string, limit int) (*NorthQueueSnapshot, error) {
	app, err := r.store.GetNorthApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, nil
	}
	r.mu.RLock()
	nr := r.northApps[appID]
	r.mu.RUnlock()
	if nr != nil {
		if q, ok := nr.handler.(*queuedNorth); ok {
			snap := q.InspectQueue(appID, limit)
			return &snap, nil
		}
	}

	snap := NorthQueueSnapshot{
		AppID:       appID,
		Running:     nr != nil && nr.handler != nil,
		Connected:   nr != nil && northConnected(nr.handler),
		DiskEnabled: r.queueDir != "",
		Items:       []NorthQueueItem{},
	}
	if r.queueDir == "" {
		return &snap, nil
	}
	dbPath, _ := queueFileForApp(r.queueDir, appID)
	if info, statErr := os.Stat(dbPath); statErr != nil || info.IsDir() {
		return &snap, nil
	}
	dq, openErr := OpenDiskQueue(dbPath, r.maxQueueBytes)
	if openErr != nil {
		return nil, openErr
	}
	defer func() { _ = dq.Close() }()
	sum := dq.Summary()
	snap.DiskDepth = sum.Depth
	snap.DiskBytes = sum.Bytes
	snap.OldestAt = sum.OldestAt
	snap.NewestAt = sum.NewestAt
	if limit <= 0 {
		limit = 20
	} else if limit > 100 {
		limit = 100
	}
	if records, peekErr := dq.PeekBatch(limit); peekErr == nil {
		for _, rec := range records {
			snap.Items = append(snap.Items, NorthQueueItem{
				ID:        rec.ID,
				GroupID:   rec.Message.GroupID,
				ProductID: rec.Message.ProductID,
				DeviceID:  rec.Message.DeviceID,
				Type:      rec.Message.Type,
				SizeBytes: rec.SizeBytes,
				CreatedAt: rec.CreatedAt,
				Timestamp: rec.Message.Timestamp,
			})
		}
	}
	return &snap, nil
}

// FlushNorthAppQueue 触发运行中北向应用的磁盘队列立即补发重放。
func (r *Runner) FlushNorthAppQueue(ctx context.Context, appID string) (*NorthQueueFlushResult, error) {
	app, err := r.store.GetNorthApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, nil
	}
	r.mu.RLock()
	nr := r.northApps[appID]
	r.mu.RUnlock()
	if nr == nil || nr.handler == nil {
		return nil, fmt.Errorf("north app %s is not running", appID)
	}
	q, ok := nr.handler.(*queuedNorth)
	if !ok {
		return &NorthQueueFlushResult{Connected: northConnected(nr.handler)}, nil
	}
	res, err := q.FlushQueue(ctx)
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// ClearNorthAppQueue 清空指定北向应用的持久化磁盘队列（支持运行中或已停用实例）。
func (r *Runner) ClearNorthAppQueue(ctx context.Context, appID string) (int64, bool, error) {
	app, err := r.store.GetNorthApp(ctx, appID)
	if err != nil {
		return 0, false, err
	}
	if app == nil {
		return 0, false, nil
	}
	r.mu.RLock()
	nr := r.northApps[appID]
	r.mu.RUnlock()
	if nr != nil {
		if q, ok := nr.handler.(*queuedNorth); ok {
			n, cErr := q.ClearQueue()
			return n, true, cErr
		}
	}
	if r.queueDir == "" {
		return 0, true, nil
	}
	dbPath, _ := queueFileForApp(r.queueDir, appID)
	if info, statErr := os.Stat(dbPath); statErr != nil || info.IsDir() {
		return 0, true, nil
	}
	dq, openErr := OpenDiskQueue(dbPath, r.maxQueueBytes)
	if openErr != nil {
		return 0, true, openErr
	}
	defer func() { _ = dq.Close() }()
	n, cErr := dq.Clear()
	return n, true, cErr
}
