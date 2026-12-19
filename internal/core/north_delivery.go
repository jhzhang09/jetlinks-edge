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
)

// queuedNorth 为每个北向应用提供独立、有界、可重试的投递队列。
// 磁盘只由唯一的消费者按出队顺序写入，避免实时消息越过尚未发送的积压。
// 生产者在内存队列已满时丢弃最新一条，不把新消息直接写入磁盘。
type queuedNorth struct {
	target         NorthMessageHandler
	ctx            context.Context
	cancel         context.CancelFunc
	queue          chan NorthMessage
	disk           *DiskQueue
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
		replayInterval: northDefaultReplayInterval,
	}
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
	q.disk = disk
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

func (q *queuedNorth) run() {
	defer q.wg.Done()
	for {
		if q.ctx.Err() != nil {
			q.spillChannel()
			return
		}
		if q.disk != nil && q.disk.Depth() > 0 && northConnected(q.target) {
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
		if q.disk != nil && !northConnected(q.target) {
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
	case message := <-q.queue:
		q.spillOne(message)
		return true
	case <-timer.C:
		return true
	}
}

func (q *queuedNorth) deliverLive(message NorthMessage) {
	if q.disk != nil && !northConnected(q.target) {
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
		if q.disk != nil && !northConnected(q.target) {
			q.spillOne(message)
			return
		}
		if attempt == northDeliveryAttempts {
			if q.disk != nil {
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
	if q.disk == nil {
		return false
	}
	batch, err := q.disk.PeekBatch(1)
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
	if err := q.disk.Ack([]int64{rec.ID}); err != nil {
		return false
	}
	q.delivered.Add(1)
	q.diskReplayed.Add(1)
	return true
}

func (q *queuedNorth) spillOne(message NorthMessage) {
	if q.disk == nil {
		if q.ctx.Err() == nil {
			q.failed.Add(1)
		}
		return
	}
	if err := q.disk.Enqueue(message); err != nil {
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
	case <-timer.C:
		return true
	}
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
	if q.disk != nil {
		if err := q.disk.Close(); err != nil && closeErr == nil {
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
	if q.disk != nil {
		depth, bytes := q.disk.Stats()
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
