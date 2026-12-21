package core

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

const (
	northDeliveryQueueSize      = 1024
	northDeliveryAttempts       = 5
	northDeliveryAttemptTimeout = 10 * time.Second
	northDefaultReplayInterval  = 2 * time.Second
	northManualFlushBatchLimit  = 100
)

// NorthQueueItem 表示磁盘队列中的一条待补发消息预览。
type NorthQueueItem struct {
	ID        int64     `json:"id"`
	GroupID   string    `json:"groupId"`
	ProductID string    `json:"productId,omitempty"`
	DeviceID  string    `json:"deviceId,omitempty"`
	Type      string    `json:"type"`
	SizeBytes int64     `json:"sizeBytes"`
	CreatedAt time.Time `json:"createdAt"`
	Timestamp time.Time `json:"timestamp"`
}

// NorthQueueSnapshot 描述北向应用内存与磁盘队列的实时快照。
type NorthQueueSnapshot struct {
	AppID           string           `json:"appId"`
	Running         bool             `json:"running"`
	Connected       bool             `json:"connected"`
	DiskEnabled     bool             `json:"diskEnabled"`
	DiskDepth       int64            `json:"diskDepth"`
	DiskBytes       int64            `json:"diskBytes"`
	MemoryQueued    int64            `json:"memoryQueued"`
	Enqueued        int64            `json:"enqueued"`
	Delivered       int64            `json:"delivered"`
	Failed          int64            `json:"failed"`
	Dropped         int64            `json:"dropped"`
	DiskSpilled     int64            `json:"diskSpilled"`
	DiskReplayed    int64            `json:"diskReplayed"`
	OldestAt        *time.Time       `json:"oldestAt,omitempty"`
	NewestAt        *time.Time       `json:"newestAt,omitempty"`
	Items           []NorthQueueItem `json:"items"`
}

// NorthQueueFlushResult 描述一次手动触发补发重放的执行结果。
type NorthQueueFlushResult struct {
	Replayed  int64 `json:"replayed"`
	Remaining int64 `json:"remaining"`
	Connected bool  `json:"connected"`
}

type queueFlushReq struct {
	reply chan NorthQueueFlushResult
}

// queuedNorth 为每个北向应用提供独立、有界、可重试的投递队列。
// 磁盘只由唯一的消费者按出队顺序写入，避免实时消息越过尚未发送的积压。
// 生产者在内存队列已满时丢弃最新一条，不把新消息直接写入磁盘。
type queuedNorth struct {
	target         NorthMessageHandler
	ctx            context.Context
	cancel         context.CancelFunc
	queue          chan NorthMessage
	flushCh        chan queueFlushReq
	disk           *DiskQueue
	diskMu         sync.RWMutex
	replayInterval time.Duration
	wg             sync.WaitGroup

	enqueued     atomic.Int64
	delivered    atomic.Int64
	failed       atomic.Int64
	dropped      atomic.Int64
	diskSpilled  atomic.Int64
	diskReplayed atomic.Int64

	// sendMu 串行化入队与关闭时的排空，避免 OnMessage 已返回成功但消息还留在即将丢弃的通道里。
	sendMu sync.Mutex

	// started 为 false 时只缓冲，不投递。热更新用它先接住上报，再打开新的磁盘队列。
	started bool
	// handover 在本队列已关闭后，把迟到的上报转给替换实例，避免热更新窗口丢消息。
	handover func(context.Context, NorthMessage) error
}

func newQueuedNorth(parent context.Context, target NorthMessageHandler) *queuedNorth {
	return newQueuedNorthWithDisk(parent, target, nil, 0)
}

func newQueuedNorthWithDisk(parent context.Context, target NorthMessageHandler, disk *DiskQueue, replayInterval time.Duration) *queuedNorth {
	if replayInterval <= 0 {
		replayInterval = northDefaultReplayInterval
	}
	ctx, cancel := context.WithCancel(parent)
	queued := &queuedNorth{
		target:         target,
		ctx:            ctx,
		cancel:         cancel,
		queue:          make(chan NorthMessage, northDeliveryQueueSize),
		flushCh:        make(chan queueFlushReq, 1),
		disk:           disk,
		replayInterval: replayInterval,
		started:        true,
	}
	queued.wg.Add(1)
	go queued.run()
	return queued
}

// newBufferedQueuedNorth 先接住上报，等磁盘队列就绪后再 startDelivery。
func newBufferedQueuedNorth(parent context.Context, target NorthMessageHandler) *queuedNorth {
	ctx, cancel := context.WithCancel(parent)
	return &queuedNorth{
		target:         target,
		ctx:            ctx,
		cancel:         cancel,
		queue:          make(chan NorthMessage, northDeliveryQueueSize),
		flushCh:        make(chan queueFlushReq, 1),
		replayInterval: northDefaultReplayInterval,
	}
}

func (q *queuedNorth) getDisk() *DiskQueue {
	q.diskMu.RLock()
	d := q.disk
	q.diskMu.RUnlock()
	return d
}

// SetHandover 在关闭后把仍打到旧队列的上报转给新队列。
func (q *queuedNorth) SetHandover(fn func(context.Context, NorthMessage) error) {
	if q == nil {
		return
	}
	q.sendMu.Lock()
	q.handover = fn
	q.sendMu.Unlock()
}

// startDelivery 挂上磁盘队列并开始消费。磁盘积压先于内存里的新上报。
func (q *queuedNorth) startDelivery(disk *DiskQueue) {
	if q == nil {
		if disk != nil {
			_ = disk.Close()
		}
		return
	}
	q.sendMu.Lock()
	defer q.sendMu.Unlock()
	if q.ctx.Err() != nil {
		if disk != nil {
			_ = disk.Close()
		}
		return
	}
	q.diskMu.Lock()
	q.disk = disk
	q.diskMu.Unlock()
	if q.started {
		return
	}
	q.started = true
	q.wg.Add(1)
	go q.run()
}

func (q *queuedNorth) OnMessage(ctx context.Context, message NorthMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.sendMu.Lock()
	if q.ctx.Err() != nil {
		hand := q.handover
		q.sendMu.Unlock()
		if hand != nil {
			return hand(ctx, message)
		}
		return q.ctx.Err()
	}
	select {
	case q.queue <- message:
		q.sendMu.Unlock()
		q.enqueued.Add(1)
		return nil
	default:
		q.sendMu.Unlock()
		q.dropped.Add(1)
		return fmt.Errorf("north delivery queue is full")
	}
}

func (q *queuedNorth) handleFlush(req queueFlushReq) {
	var replayed int64
	disk := q.getDisk()
	connected := northConnected(q.target)
	if disk != nil && connected {
		for i := 0; i < northManualFlushBatchLimit; i++ {
			if q.ctx.Err() != nil || disk.Depth() == 0 || !northConnected(q.target) {
				break
			}
			if !q.replayOne() {
				break
			}
			replayed++
		}
	}
	var remaining int64
	if disk != nil {
		remaining = disk.Depth()
	}
	req.reply <- NorthQueueFlushResult{
		Replayed:  replayed,
		Remaining: remaining,
		Connected: northConnected(q.target),
	}
}

func (q *queuedNorth) run() {
	defer q.wg.Done()
	for {
		if q.ctx.Err() != nil {
			q.spillChannel()
			return
		}
		select {
		case req := <-q.flushCh:
			q.handleFlush(req)
			continue
		default:
		}
		disk := q.getDisk()
		if disk != nil && disk.Depth() > 0 && northConnected(q.target) {
			if q.replayOne() {
				continue
			}
			if q.ctx.Err() != nil {
				q.spillChannel()
				return
			}
			// 重放失败时不读取内存队列，否则更新的实时消息会越过磁盘积压。
			if !q.wait(q.replayInterval) {
				q.spillChannel()
				return
			}
			continue
		}
		if disk != nil && !northConnected(q.target) {
			q.spillChannel()
			if !q.waitForMessageOrInterval() {
				q.spillChannel()
				return
			}
			continue
		}
		select {
		case <-q.ctx.Done():
			q.spillChannel()
			return
		case req := <-q.flushCh:
			q.handleFlush(req)
		case message := <-q.queue:
			q.deliverLive(message)
		}
	}
}

func (q *queuedNorth) waitForMessageOrInterval() bool {
	timer := time.NewTimer(q.replayInterval)
	defer timer.Stop()
	select {
	case <-q.ctx.Done():
		return false
	case req := <-q.flushCh:
		q.handleFlush(req)
		return true
	case message := <-q.queue:
		q.spillOne(message)
		return true
	case <-timer.C:
		return true
	}
}

func (q *queuedNorth) deliverLive(message NorthMessage) {
	disk := q.getDisk()
	if disk != nil && !northConnected(q.target) {
		q.spillOne(message)
		return
	}
	delay := 100 * time.Millisecond
	for attempt := 1; attempt <= northDeliveryAttempts; attempt++ {
		if q.ctx.Err() != nil {
			q.spillOne(message)
			return
		}
		attemptCtx, cancel := context.WithTimeout(q.ctx, northDeliveryAttemptTimeout)
		err := q.target.OnMessage(attemptCtx, message)
		cancel()
		if err == nil {
			q.delivered.Add(1)
			return
		}
		if q.ctx.Err() != nil {
			q.spillOne(message)
			return
		}
		if disk != nil && !northConnected(q.target) {
			q.spillOne(message)
			return
		}
		if attempt == northDeliveryAttempts {
			if disk != nil {
				q.spillOne(message)
				return
			}
			q.failed.Add(1)
			return
		}
		if !q.wait(delay) {
			q.spillOne(message)
			return
		}
		if delay < 2*time.Second {
			delay *= 2
		}
	}
}

func (q *queuedNorth) replayOne() bool {
	disk := q.getDisk()
	if disk == nil {
		return false
	}
	batch, err := disk.PeekBatch(1)
	if err != nil || len(batch) == 0 {
		return err == nil
	}
	if q.ctx.Err() != nil || !northConnected(q.target) {
		return false
	}
	rec := batch[0]
	attemptCtx, cancel := context.WithTimeout(q.ctx, northDeliveryAttemptTimeout)
	err = q.target.OnMessage(attemptCtx, rec.Message)
	cancel()
	if err != nil {
		return false
	}
	if err := disk.Ack([]int64{rec.ID}); err != nil {
		return false
	}
	q.delivered.Add(1)
	q.diskReplayed.Add(1)
	return true
}

func (q *queuedNorth) spillOne(message NorthMessage) {
	disk := q.getDisk()
	if disk == nil {
		if q.ctx.Err() == nil {
			q.failed.Add(1)
		}
		return
	}
	if err := disk.Enqueue(message); err != nil {
		q.failed.Add(1)
		return
	}
	q.diskSpilled.Add(1)
}

func (q *queuedNorth) spillChannel() {
	for {
		select {
		case message := <-q.queue:
			q.spillOne(message)
		default:
			return
		}
	}
}

func (q *queuedNorth) wait(delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-q.ctx.Done():
		return false
	case req := <-q.flushCh:
		q.handleFlush(req)
		return true
	case <-timer.C:
		return true
	}
}

func (q *queuedNorth) InspectQueue(appID string, limit int) NorthQueueSnapshot {
	if limit <= 0 {
		limit = 20
	} else if limit > 100 {
		limit = 100
	}
	snap := NorthQueueSnapshot{
		AppID:        appID,
		Running:      true,
		Connected:    northConnected(q.target),
		MemoryQueued: int64(len(q.queue)),
		Enqueued:     q.enqueued.Load(),
		Delivered:    q.delivered.Load(),
		Failed:       q.failed.Load(),
		Dropped:      q.dropped.Load(),
		DiskSpilled:  q.diskSpilled.Load(),
		DiskReplayed: q.diskReplayed.Load(),
		Items:        []NorthQueueItem{},
	}
	disk := q.getDisk()
	if disk == nil {
		return snap
	}
	snap.DiskEnabled = true
	sum := disk.Summary()
	snap.DiskDepth = sum.Depth
	snap.DiskBytes = sum.Bytes
	snap.OldestAt = sum.OldestAt
	snap.NewestAt = sum.NewestAt
	if records, err := disk.PeekBatch(limit); err == nil {
		snap.Items = make([]NorthQueueItem, 0, len(records))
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
	return snap
}

func (q *queuedNorth) FlushQueue(ctx context.Context) (NorthQueueFlushResult, error) {
	req := queueFlushReq{reply: make(chan NorthQueueFlushResult, 1)}
	select {
	case <-ctx.Done():
		return NorthQueueFlushResult{}, ctx.Err()
	case <-q.ctx.Done():
		return NorthQueueFlushResult{}, q.ctx.Err()
	case q.flushCh <- req:
	}
	select {
	case <-ctx.Done():
		return NorthQueueFlushResult{}, ctx.Err()
	case <-q.ctx.Done():
		return NorthQueueFlushResult{}, q.ctx.Err()
	case res := <-req.reply:
		return res, nil
	}
}

func (q *queuedNorth) ClearQueue() (int64, error) {
	disk := q.getDisk()
	if disk == nil {
		return 0, nil
	}
	return disk.Clear()
}

func (q *queuedNorth) Close() error {
	q.sendMu.Lock()
	q.cancel()
	started := q.started
	q.sendMu.Unlock()
	if started {
		q.wg.Wait()
	}
	q.sendMu.Lock()
	q.spillChannel()
	q.handover = nil
	q.sendMu.Unlock()
	var closeErr error
	if lifecycle, ok := q.target.(NorthLifecycle); ok {
		closeErr = lifecycle.Close()
	}
	if disk := q.getDisk(); disk != nil {
		if err := disk.Close(); err != nil && closeErr == nil {
			closeErr = err
		}
	}
	return closeErr
}

func (q *queuedNorth) State() *NorthState {
	state := &NorthState{Connected: true, Stats: map[string]int64{}}
	if reporter, ok := q.target.(NorthStateReporter); ok {
		if reported := reporter.State(); reported != nil {
			state.Connected = reported.Connected
			state.LastError = reported.LastError
			for key, value := range reported.Stats {
				state.Stats[key] = value
			}
		}
	}
	state.Stats["deliveryEnqueued"] = q.enqueued.Load()
	state.Stats["deliverySucceeded"] = q.delivered.Load()
	state.Stats["deliveryFailed"] = q.failed.Load()
	state.Stats["deliveryDropped"] = q.dropped.Load()
	state.Stats["deliveryQueued"] = int64(len(q.queue))
	if disk := q.getDisk(); disk != nil {
		depth, bytes := disk.Stats()
		state.Stats["queueDepth"] = depth
		state.Stats["queueBytes"] = bytes
		state.Stats["diskSpilled"] = q.diskSpilled.Load()
		state.Stats["diskReplayed"] = q.diskReplayed.Load()
	}
	return state
}

func (q *queuedNorth) RegisterGroup(group *Group) bool {
	if register, ok := q.target.(NorthGroupBinder); ok {
		return register.RegisterGroup(group)
	}
	return true
}

func (q *queuedNorth) DeregisterGroup(group *Group) {
	if register, ok := q.target.(NorthGroupBinder); ok {
		register.DeregisterGroup(group)
	}
}

func (q *queuedNorth) RegisterBinding(group *Group, binding GroupNorthAppBinding) bool {
	if aware, ok := q.target.(BindingAwareNorth); ok {
		return aware.RegisterBinding(group, binding)
	}
	return q.RegisterGroup(group)
}

func (q *queuedNorth) DeregisterBinding(group *Group, binding GroupNorthAppBinding) {
	if aware, ok := q.target.(BindingAwareNorth); ok {
		aware.DeregisterBinding(group, binding)
		return
	}
	q.DeregisterGroup(group)
}
