package externalplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

type v2HostHandler func(ctx context.Context, method string, payload json.RawMessage) (interface{}, error)

type v2InstanceEntry struct {
	instanceID  string
	initPayload interface{}
	hostCall    v2HostHandler
	reinitHook  func(ctx context.Context, c *processClient) error

	initMu    sync.Mutex
	initedGen uint64
	closed    bool
}

// v2ProcessPool 为同一 v2 外部插件类型维护单一共享子进程池，并按 instanceId 多路复用 RPC 请求。
type v2ProcessPool struct {
	manifest Manifest
	ctx      context.Context

	instancesMu sync.RWMutex
	instances   map[string]*v2InstanceEntry

	procMu      sync.Mutex
	client      *processClient
	gen         uint64
	failures    int
	nextStartAt time.Time
	poolClosed  bool

	seq atomic.Uint64
}

func newV2ProcessPool(ctx context.Context, manifest Manifest) *v2ProcessPool {
	return &v2ProcessPool{
		manifest:  manifest,
		ctx:       ctx,
		instances: make(map[string]*v2InstanceEntry),
	}
}

func (p *v2ProcessPool) nextInstanceID(prefix string) string {
	return prefix + "-" + strconv.FormatUint(p.seq.Add(1), 10)
}

func (p *v2ProcessPool) registerEntry(entry *v2InstanceEntry) {
	p.instancesMu.Lock()
	p.instances[entry.instanceID] = entry
	p.instancesMu.Unlock()
}

func (p *v2ProcessPool) ensureProcess() (*processClient, uint64, error) {
	p.procMu.Lock()
	defer p.procMu.Unlock()

	if p.poolClosed {
		return nil, 0, errors.New("external plugin pool closed")
	}
	if p.client != nil && p.client.running() {
		return p.client, p.gen, nil
	}
	if !p.nextStartAt.IsZero() && time.Now().Before(p.nextStartAt) {
		return nil, 0, fmt.Errorf("external plugin %s start delayed until %s", p.manifest.Descriptor.Type, p.nextStartAt.Format(time.RFC3339))
	}
	client, err := startProcessV2(p.ctx, p.manifest, p.dispatchHostCall)
	if err != nil {
		p.failures++
		p.nextStartAt = time.Now().Add(backoffDuration(time.Second, p.failures))
		return nil, 0, err
	}
	p.failures = 0
	p.nextStartAt = time.Time{}
	p.gen++
	p.client = client
	return client, p.gen, nil
}

func (p *v2ProcessPool) ensureInstance(ctx context.Context, entry *v2InstanceEntry) (*processClient, error) {
	client, gen, err := p.ensureProcess()
	if err != nil {
		return nil, err
	}

	entry.initMu.Lock()
	defer entry.initMu.Unlock()

	if entry.closed {
		return nil, errors.New("external plugin instance closed")
	}
	if entry.initedGen == gen {
		return client, nil
	}
	if err := client.callInstance(ctx, entry.instanceID, "initInstance", entry.initPayload, nil); err != nil {
		return nil, err
	}
	if entry.reinitHook != nil {
		if err := entry.reinitHook(ctx, client); err != nil {
			return nil, err
		}
	}
	entry.initedGen = gen
	return client, nil
}

func (p *v2ProcessPool) closeInstance(ctx context.Context, instanceID string) {
	p.instancesMu.Lock()
	entry := p.instances[instanceID]
	delete(p.instances, instanceID)
	remaining := len(p.instances)
	p.instancesMu.Unlock()

	if entry != nil {
		entry.initMu.Lock()
		entry.closed = true
		entry.initMu.Unlock()
	}

	p.procMu.Lock()
	client := p.client
	if remaining == 0 {
		p.client = nil
	}
	p.procMu.Unlock()

	if client != nil && client.running() {
		callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_ = client.callInstance(callCtx, instanceID, "closeInstance", map[string]interface{}{"instanceId": instanceID}, nil)
		cancel()
	}
	if remaining == 0 && client != nil {
		client.close()
	}
}

func (p *v2ProcessPool) closeAll() {
	p.procMu.Lock()
	p.poolClosed = true
	client := p.client
	p.client = nil
	p.procMu.Unlock()

	p.instancesMu.Lock()
	for id, entry := range p.instances {
		entry.initMu.Lock()
		entry.closed = true
		entry.initMu.Unlock()
		delete(p.instances, id)
	}
	p.instancesMu.Unlock()

	if client != nil {
		client.close()
	}
}

func (p *v2ProcessPool) dispatchHostCall(ctx context.Context, instanceID, method string, payload json.RawMessage) (interface{}, error) {
	p.instancesMu.RLock()
	entry := p.instances[instanceID]
	p.instancesMu.RUnlock()
	if entry == nil || entry.hostCall == nil {
		return nil, fmt.Errorf("unknown plugin instance %q for host call %s", instanceID, method)
	}
	return entry.hostCall(ctx, method, payload)
}

// ---------- V2 Driver Adapter ----------

type driverAdapterV2 struct {
	pool       *v2ProcessPool
	name       string
	instanceID string
	config     core.DriverConfig
	entry      *v2InstanceEntry

	mu           sync.RWMutex
	status       core.DriverStatus
	pushFn       func(groupID string, values []core.TagValue)
	syncedGroups map[string]syncedGroupV2
}

type syncedGroupV2 struct {
	group *core.Group
	tags  []*core.Tag
}

var (
	_ core.DriverLifecycle = (*driverAdapterV2)(nil)
	_ core.TagReader       = (*driverAdapterV2)(nil)
	_ core.TagWriter       = (*driverAdapterV2)(nil)
	_ core.BatchTagWriter  = (*driverAdapterV2)(nil)
	_ core.TagValidator    = (*driverAdapterV2)(nil)
	_ core.GroupSyncer     = (*driverAdapterV2)(nil)
	_ core.NodeBrowser     = (*driverAdapterV2)(nil)
	_ core.FunctionInvoker = (*driverAdapterV2)(nil)
	_ core.DataPusher      = (*driverAdapterV2)(nil)
)

func newDriverAdapterV2(pool *v2ProcessPool, name string, config core.DriverConfig) *driverAdapterV2 {
	instanceID := pool.nextInstanceID("drv-" + name)
	d := &driverAdapterV2{
		pool:         pool,
		name:         name,
		instanceID:   instanceID,
		config:       config,
		status:       core.DriverStatus{Stats: map[string]int64{}},
		syncedGroups: make(map[string]syncedGroupV2),
	}
	entry := &v2InstanceEntry{
		instanceID: instanceID,
		initPayload: map[string]interface{}{
			"instanceId": instanceID,
			"name":       name,
			"config":     config.Config,
		},
		hostCall:   d.handleHostCall,
		reinitHook: d.reinitGroups,
	}
	d.entry = entry
	pool.registerEntry(entry)
	return d
}

func (d *driverAdapterV2) reinitGroups(ctx context.Context, client *processClient) error {
	d.mu.RLock()
	snapshot := make([]syncedGroupV2, 0, len(d.syncedGroups))
	for _, sg := range d.syncedGroups {
		snapshot = append(snapshot, sg)
	}
	d.mu.RUnlock()

	for _, sg := range snapshot {
		if err := client.callInstance(ctx, d.instanceID, "syncGroup", map[string]interface{}{
			"group": sg.group,
			"tags":  sg.tags,
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (d *driverAdapterV2) handleHostCall(_ context.Context, method string, payload json.RawMessage) (interface{}, error) {
	switch method {
	case "pushValues":
		var req struct {
			GroupID string          `json:"groupId"`
			Values  []core.TagValue `json:"values"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, fmt.Errorf("decode pushValues: %w", err)
		}
		d.mu.RLock()
		fn := d.pushFn
		d.mu.RUnlock()
		if fn != nil {
			fn(req.GroupID, req.Values)
		}
		return map[string]interface{}{"accepted": len(req.Values)}, nil
	default:
		return nil, fmt.Errorf("unsupported driver v2 host call: %s", method)
	}
}

func (d *driverAdapterV2) Name() string { return d.name }

func (d *driverAdapterV2) Connect(ctx context.Context) error {
	client, err := d.pool.ensureInstance(ctx, d.entry)
	if err != nil {
		d.recordError(err)
		return err
	}
	var st core.DriverStatus
	if err := client.callInstance(ctx, d.instanceID, "status", nil, &st); err != nil {
		// Connect succeeded even if optional status RPC returns error
		d.mu.Lock()
		d.status.Connected = true
		d.status.LastError = ""
		d.status.LastTime = time.Now()
		d.mu.Unlock()
		return nil
	}
	d.mu.Lock()
	d.status = st
	if d.status.Stats == nil {
		d.status.Stats = map[string]int64{}
	}
	d.mu.Unlock()
	return nil
}

func (d *driverAdapterV2) Disconnect() error {
	d.pool.closeInstance(context.Background(), d.instanceID)
	d.mu.Lock()
	d.status.Connected = false
	d.status.LastTime = time.Now()
	d.mu.Unlock()
	return nil
}

func (d *driverAdapterV2) Status() core.DriverStatus {
	d.pool.procMu.Lock()
	client := d.pool.client
	gen := d.pool.gen
	d.pool.procMu.Unlock()

	if client != nil && client.running() {
		d.entry.initMu.Lock()
		inited := !d.entry.closed && d.entry.initedGen == gen
		d.entry.initMu.Unlock()
		if inited {
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			var st core.DriverStatus
			err := client.callInstance(ctx, d.instanceID, "status", nil, &st)
			cancel()
			if err == nil {
				d.mu.Lock()
				if st.Stats == nil {
					st.Stats = map[string]int64{}
				}
				d.status = st
				d.mu.Unlock()
				return core.DriverStatus{
					Connected: st.Connected,
					LastError: st.LastError,
					LastTime:  st.LastTime,
					Stats:     cloneStats(st.Stats),
				}
			}
		}
	}

	d.mu.RLock()
	defer d.mu.RUnlock()
	status := d.status
	status.Stats = cloneStats(status.Stats)
	if client == nil || !client.running() {
		status.Connected = false
	}
	return status
}

func (d *driverAdapterV2) ReadTags(ctx context.Context, tags []core.Tag) ([]core.TagValue, error) {
	client, err := d.pool.ensureInstance(ctx, d.entry)
	if err != nil {
		d.recordError(err)
		return nil, err
	}
	var values []core.TagValue
	if err := client.callInstance(ctx, d.instanceID, "readTags", map[string]interface{}{"tags": tags}, &values); err != nil {
		d.mu.Lock()
		if d.status.Stats == nil {
			d.status.Stats = map[string]int64{}
		}
		d.status.Stats["err.read"]++
		d.status.LastError = err.Error()
		d.status.LastTime = time.Now()
		d.mu.Unlock()
		return nil, err
	}
	d.mu.Lock()
	if d.status.Stats == nil {
		d.status.Stats = map[string]int64{}
	}
	d.status.Connected = true
	d.status.LastError = ""
	d.status.LastTime = time.Now()
	d.status.Stats["ok.read"]++
	d.mu.Unlock()
	return values, nil
}

func (d *driverAdapterV2) WriteTag(ctx context.Context, tag core.Tag, value interface{}) error {
	client, err := d.pool.ensureInstance(ctx, d.entry)
	if err != nil {
		d.recordError(err)
		return err
	}
	if err := client.callInstance(ctx, d.instanceID, "writeTag", map[string]interface{}{"tag": tag, "value": value}, nil); err != nil {
		d.recordError(err)
		return err
	}
	return nil
}

func (d *driverAdapterV2) WriteTags(ctx context.Context, writes []core.TagWrite) []core.TagWriteResult {
	results := make([]core.TagWriteResult, len(writes))
	for i, w := range writes {
		results[i] = core.TagWriteResult{TagID: w.Tag.ID}
	}
	client, err := d.pool.ensureInstance(ctx, d.entry)
	if err != nil {
		d.recordError(err)
		for i := range results {
			results[i].Error = err
		}
		return results
	}
	var raw []struct {
		TagID string `json:"tagId"`
		Error string `json:"error,omitempty"`
	}
	if err := client.callInstance(ctx, d.instanceID, "writeTags", map[string]interface{}{"writes": writes}, &raw); err != nil {
		d.recordError(err)
		for i := range results {
			results[i].Error = err
		}
		return results
	}
	for i := range results {
		if i < len(raw) {
			if raw[i].TagID != "" {
				results[i].TagID = raw[i].TagID
			}
			if raw[i].Error != "" {
				results[i].Error = errors.New(raw[i].Error)
			}
		}
	}
	return results
}

func (d *driverAdapterV2) ValidateTag(tag core.Tag) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client, err := d.pool.ensureInstance(ctx, d.entry)
	if err != nil {
		return err
	}
	return client.callInstance(ctx, d.instanceID, "validateTag", map[string]interface{}{"tag": tag}, nil)
}

func (d *driverAdapterV2) SyncGroup(ctx context.Context, group *core.Group, tags []*core.Tag) error {
	if group == nil || group.ID == "" {
		return nil
	}
	d.mu.Lock()
	d.syncedGroups[group.ID] = syncedGroupV2{group: group, tags: tags}
	d.mu.Unlock()

	client, err := d.pool.ensureInstance(ctx, d.entry)
	if err != nil {
		return err
	}
	return client.callInstance(ctx, d.instanceID, "syncGroup", map[string]interface{}{"group": group, "tags": tags}, nil)
}

func (d *driverAdapterV2) RemoveGroup(ctx context.Context, groupID string) error {
	d.mu.Lock()
	delete(d.syncedGroups, groupID)
	d.mu.Unlock()

	client, err := d.pool.ensureInstance(ctx, d.entry)
	if err != nil {
		return err
	}
	return client.callInstance(ctx, d.instanceID, "removeGroup", map[string]interface{}{"groupId": groupID}, nil)
}

func (d *driverAdapterV2) Browse(ctx context.Context, nodeID string) ([]core.NodeItem, error) {
	client, err := d.pool.ensureInstance(ctx, d.entry)
	if err != nil {
		d.recordError(err)
		return nil, err
	}
	var nodes []core.NodeItem
	if err := client.callInstance(ctx, d.instanceID, "browse", map[string]interface{}{"nodeId": nodeID}, &nodes); err != nil {
		d.recordError(err)
		return nil, err
	}
	return nodes, nil
}

func (d *driverAdapterV2) InvokeFunction(ctx context.Context, functionID string, inputs interface{}) (interface{}, error) {
	client, err := d.pool.ensureInstance(ctx, d.entry)
	if err != nil {
		d.recordError(err)
		return nil, err
	}
	var output interface{}
	if err := client.callInstance(ctx, d.instanceID, "invokeFunction", map[string]interface{}{"functionId": functionID, "inputs": inputs}, &output); err != nil {
		d.recordError(err)
		return nil, err
	}
	return output, nil
}

func (d *driverAdapterV2) SetPushHandler(fn func(groupID string, values []core.TagValue)) {
	d.mu.Lock()
	d.pushFn = fn
	d.mu.Unlock()
}

func (d *driverAdapterV2) recordError(err error) {
	d.mu.Lock()
	d.status.LastError = err.Error()
	d.status.LastTime = time.Now()
	d.mu.Unlock()
}

// ---------- V2 North Adapter ----------

type northAdapterV2 struct {
	pool       *v2ProcessPool
	appID      string
	instanceID string
	config     core.NorthAppConfig
	entry      *v2InstanceEntry

	mu       sync.RWMutex
	state    core.NorthState
	bindings map[string]northBindingV2
}

type northBindingV2 struct {
	group   *core.Group
	binding core.GroupNorthAppBinding
}

var (
	_ core.NorthMessageHandler = (*northAdapterV2)(nil)
	_ core.NorthLifecycle      = (*northAdapterV2)(nil)
	_ core.NorthStateReporter  = (*northAdapterV2)(nil)
	_ core.BindingAwareNorth   = (*northAdapterV2)(nil)
)

func newNorthAdapterV2(ctx context.Context, pool *v2ProcessPool, appID string, config core.NorthAppConfig) (*northAdapterV2, error) {
	instanceID := pool.nextInstanceID("north-" + appID)
	a := &northAdapterV2{
		pool:       pool,
		appID:      appID,
		instanceID: instanceID,
		config:     config,
		state:      core.NorthState{Stats: map[string]int64{}},
		bindings:   make(map[string]northBindingV2),
	}
	entry := &v2InstanceEntry{
		instanceID: instanceID,
		initPayload: map[string]interface{}{
			"instanceId": instanceID,
			"appId":      appID,
			"config":     config.Config,
		},
		hostCall:   a.handleHostCall,
		reinitHook: a.reinitBindings,
	}
	a.entry = entry
	pool.registerEntry(entry)

	if _, err := pool.ensureInstance(ctx, entry); err != nil {
		pool.closeInstance(context.Background(), instanceID)
		return nil, err
	}
	return a, nil
}

func (a *northAdapterV2) reinitBindings(ctx context.Context, client *processClient) error {
	a.mu.RLock()
	snapshot := make([]northBindingV2, 0, len(a.bindings))
	for _, b := range a.bindings {
		snapshot = append(snapshot, b)
	}
	a.mu.RUnlock()

	for _, b := range snapshot {
		if err := client.callInstance(ctx, a.instanceID, "registerBinding", map[string]interface{}{
			"group":   b.group,
			"binding": b.binding,
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (a *northAdapterV2) handleHostCall(callCtx context.Context, method string, payload json.RawMessage) (interface{}, error) {
	switch method {
	case "executeCommand":
		if a.config.CommandExecutor == nil {
			return nil, fmt.Errorf("command executor unavailable")
		}
		var command core.NorthCommand
		if err := json.Unmarshal(payload, &command); err != nil {
			return nil, fmt.Errorf("decode command: %w", err)
		}
		return a.config.CommandExecutor(callCtx, command)
	case "groupStatus", "getGroupStatus":
		if a.config.GroupStatusProvider == nil {
			return nil, fmt.Errorf("group status provider unavailable")
		}
		var request struct {
			GroupID string `json:"groupId"`
		}
		if err := json.Unmarshal(payload, &request); err != nil {
			return nil, fmt.Errorf("decode group status request: %w", err)
		}
		status, exists := a.config.GroupStatusProvider(request.GroupID)
		return map[string]interface{}{"exists": exists, "status": status}, nil
	default:
		return nil, fmt.Errorf("unsupported north v2 host call: %s", method)
	}
}

func (a *northAdapterV2) OnMessage(ctx context.Context, message core.NorthMessage) error {
	client, err := a.pool.ensureInstance(ctx, a.entry)
	if err != nil {
		a.mu.Lock()
		a.state.Connected = false
		a.state.LastError = err.Error()
		a.mu.Unlock()
		return err
	}
	if err := client.callInstance(ctx, a.instanceID, "send", map[string]interface{}{"message": message}, nil); err != nil {
		a.mu.Lock()
		a.state.LastError = err.Error()
		if a.state.Stats == nil {
			a.state.Stats = map[string]int64{}
		}
		a.state.Stats["publishFailed"]++
		a.mu.Unlock()
		return err
	}
	a.mu.Lock()
	a.state.Connected = true
	a.state.LastError = ""
	if a.state.Stats == nil {
		a.state.Stats = map[string]int64{}
	}
	a.state.Stats["published"]++
	a.mu.Unlock()
	return nil
}

func (a *northAdapterV2) RegisterBinding(g *core.Group, binding core.GroupNorthAppBinding) bool {
	if g == nil {
		return false
	}
	a.mu.Lock()
	a.bindings[g.ID] = northBindingV2{group: g, binding: binding}
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client, err := a.pool.ensureInstance(ctx, a.entry)
	if err != nil {
		return false
	}
	if err := client.callInstance(ctx, a.instanceID, "registerBinding", map[string]interface{}{
		"group":   g,
		"binding": binding,
	}, nil); err != nil {
		return false
	}
	return true
}

func (a *northAdapterV2) DeregisterBinding(g *core.Group, binding core.GroupNorthAppBinding) {
	if g == nil {
		return
	}
	a.mu.Lock()
	delete(a.bindings, g.ID)
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client, err := a.pool.ensureInstance(ctx, a.entry)
	if err != nil {
		return
	}
	_ = client.callInstance(ctx, a.instanceID, "deregisterBinding", map[string]interface{}{
		"group":   g,
		"binding": binding,
	}, nil)
}

func (a *northAdapterV2) Close() error {
	a.pool.closeInstance(context.Background(), a.instanceID)
	a.mu.Lock()
	a.state.Connected = false
	a.mu.Unlock()
	return nil
}

func (a *northAdapterV2) State() *core.NorthState {
	a.pool.procMu.Lock()
	client := a.pool.client
	gen := a.pool.gen
	a.pool.procMu.Unlock()

	if client != nil && client.running() {
		a.entry.initMu.Lock()
		inited := !a.entry.closed && a.entry.initedGen == gen
		a.entry.initMu.Unlock()
		if inited {
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			var st core.NorthState
			err := client.callInstance(ctx, a.instanceID, "status", nil, &st)
			cancel()
			if err == nil {
				a.mu.Lock()
				if st.Stats == nil {
					st.Stats = map[string]int64{}
				}
				a.state = st
				a.mu.Unlock()
				return &core.NorthState{
					Connected: st.Connected,
					LastError: st.LastError,
					Stats:     cloneStats(st.Stats),
				}
			}
		}
	}

	a.mu.RLock()
	defer a.mu.RUnlock()
	return &core.NorthState{
		Connected: a.state.Connected,
		LastError: a.state.LastError,
		Stats:     cloneStats(a.state.Stats),
	}
}
