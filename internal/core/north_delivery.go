package core

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

const (
	northDeliveryQueueSize     = 1024
	northDeliveryAttempts      = 5
	northDeliveryAttemptTimeout = 10 * time.Second
	northDiskReplayBatchSize   = 32
	northDefaultReplayInterval = 2 * time.Second
)

// queuedNorth 为每个北向应用提供独立、有界、可重试的投递队列，
// 并支持在断网或队列满时溢写 SQLite Store-and-Forward 磁盘队列并在恢复后自动重放。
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
	}
	queued.wg.Add(1)
	go queued.run()
	if disk != nil {
		queued.wg.Add(1)
		go queued.runReplay()
	}
	return queued
}

func (q *queuedNorth) OnMessage(ctx context.Context, message NorthMessage) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-q.ctx.Done():
		return q.ctx.Err()
	case q.queue <- message:
		q.enqueued.Add(1)
		return nil
	default:
		if q.disk != nil {
			if err := q.disk.Enqueue(message); err == nil {
				q.enqueued.Add(1)
				q.diskSpilled.Add(1)
				return nil
			}
		}
		q.dropped.Add(1)
		return fmt.Errorf("north delivery queue is full")
	}
}

func (q *queuedNorth) run() {
	defer q.wg.Done()
	for {
		select {
		case <-q.ctx.Done():
			return
		case message := <-q.queue:
			q.deliver(message)
		}
	}
}

func (q *queuedNorth) deliver(message NorthMessage) {
	if q.disk != nil {
		if reporter, ok := q.target.(NorthStateReporter); ok {
			if st := reporter.State(); st != nil && !st.Connected {
				if err := q.disk.Enqueue(message); err == nil {
					q.diskSpilled.Add(1)
					return
				}
			}
		}
	}

	delay := 100 * time.Millisecond
	for attempt := 1; attempt <= northDeliveryAttempts; attempt++ {
		attemptCtx, cancel := context.WithTimeout(q.ctx, northDeliveryAttemptTimeout)
		err := q.target.OnMessage(attemptCtx, message)
		cancel()
		if err == nil {
			q.delivered.Add(1)
			return
		}
		if attempt == northDeliveryAttempts {
			if q.disk != nil {
				if diskErr := q.disk.Enqueue(message); diskErr == nil {
					q.diskSpilled.Add(1)
					return
				}
			}
			q.failed.Add(1)
			return
		}
		timer := time.NewTimer(delay)
		select {
		case <-q.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if delay < 2*time.Second {
			delay *= 2
		}
	}
}

func (q *queuedNorth) runReplay() {
	defer q.wg.Done()
	ticker := time.NewTicker(q.replayInterval)
	defer ticker.Stop()
	for {
		select {
		case <-q.ctx.Done():
			return
		case <-ticker.C:
			q.replayPending()
		}
	}
}

func (q *queuedNorth) replayPending() {
	if q.disk == nil || !northConnected(q.target) {
		return
	}
	for {
		select {
		case <-q.ctx.Done():
			return
		default:
		}
		batch, err := q.disk.PeekBatch(northDiskReplayBatchSize)
		if err != nil || len(batch) == 0 {
			return
		}
		acked := make([]int64, 0, len(batch))
		failed := false
		for _, rec := range batch {
			attemptCtx, cancel := context.WithTimeout(q.ctx, northDeliveryAttemptTimeout)
			err := q.target.OnMessage(attemptCtx, rec.Message)
			cancel()
			if err != nil {
				failed = true
				break
			}
			acked = append(acked, rec.ID)
		}
		if len(acked) > 0 {
			if err := q.disk.Ack(acked); err == nil {
				q.delivered.Add(int64(len(acked)))
				q.diskReplayed.Add(int64(len(acked)))
			}
		}
		if failed || len(batch) < northDiskReplayBatchSize {
			return
		}
	}
}

func (q *queuedNorth) Close() error {
	q.cancel()
	q.wg.Wait()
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
