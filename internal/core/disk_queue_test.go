package core

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestDiskQueuePersistsAcrossReopenAndEvictsFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "north-app.db")

	msg1 := NorthMessage{GroupID: "g1", DeviceID: "d1", Type: "property-report", Timestamp: time.UnixMilli(1000), Payload: map[string]interface{}{"seq": 1}}
	msg2 := NorthMessage{GroupID: "g1", DeviceID: "d1", Type: "property-report", Timestamp: time.UnixMilli(2000), Payload: map[string]interface{}{"seq": 2}}
	msg3 := NorthMessage{GroupID: "g1", DeviceID: "d1", Type: "property-report", Timestamp: time.UnixMilli(3000), Payload: map[string]interface{}{"seq": 3}}

	q, err := OpenDiskQueue(path, 1024*1024)
	if err != nil {
		t.Fatalf("OpenDiskQueue: %v", err)
	}
	if err := q.Enqueue(msg1); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(msg2); err != nil {
		t.Fatal(err)
	}
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen and verify persistence
	q2, err := OpenDiskQueue(path, 1024*1024)
	if err != nil {
		t.Fatalf("reopen DiskQueue: %v", err)
	}
	defer func() { _ = q2.Close() }()

	if q2.Depth() != 2 {
		t.Fatalf("reopened Depth = %d, want 2", q2.Depth())
	}
	batch, err := q2.PeekBatch(10)
	if err != nil || len(batch) != 2 {
		t.Fatalf("PeekBatch got (%d, %v), want 2", len(batch), err)
	}
	if batch[0].Message.Payload["seq"] != float64(1) || batch[1].Message.Payload["seq"] != float64(2) {
		t.Fatalf("unexpected FIFO order: %+v", batch)
	}
	if err := q2.Ack([]int64{batch[0].ID}); err != nil {
		t.Fatal(err)
	}
	if q2.Depth() != 1 {
		t.Fatalf("Depth after partial Ack = %d, want 1", q2.Depth())
	}

	// Verify FIFO eviction under tight byte budget
	singleBytes := q2.Bytes()
	q3Path := filepath.Join(t.TempDir(), "capped.db")
	q3, err := OpenDiskQueue(q3Path, singleBytes+singleBytes/2)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q3.Close() }()
	for _, m := range []NorthMessage{msg1, msg2, msg3} {
		if err := q3.Enqueue(m); err != nil {
			t.Fatal(err)
		}
	}
	if q3.Depth() != 1 {
		t.Fatalf("expected FIFO eviction leaving 1 newest record, got depth=%d", q3.Depth())
	}
	rem, _ := q3.PeekBatch(5)
	if len(rem) != 1 || rem[0].Message.Payload["seq"] != float64(3) {
		t.Fatalf("expected seq=3 retained after FIFO eviction, got %+v", rem)
	}
}

type toggleFailNorth struct {
	mu      sync.Mutex
	online  bool
	msgs    []NorthMessage
	errMsg  error
}

func (n *toggleFailNorth) OnMessage(_ context.Context, msg NorthMessage) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.online {
		return n.errMsg
	}
	n.msgs = append(n.msgs, msg)
	return nil
}

func (n *toggleFailNorth) State() *NorthState {
	n.mu.Lock()
	defer n.mu.Unlock()
	return &NorthState{Connected: n.online}
}

func (n *toggleFailNorth) setOnline(v bool) {
	n.mu.Lock()
	n.online = v
	n.mu.Unlock()
}

func (n *toggleFailNorth) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.msgs)
}

func TestQueuedNorthSpillsToDiskWhenOfflineAndReplaysOnReconnect(t *testing.T) {
	dq, err := OpenDiskQueue(filepath.Join(t.TempDir(), "spill.db"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	target := &toggleFailNorth{online: false, errMsg: context.DeadlineExceeded}
	q := newQueuedNorthWithDisk(context.Background(), target, dq, 100*time.Millisecond)
	defer func() { _ = q.Close() }()

	if err := q.OnMessage(context.Background(), NorthMessage{
		GroupID: "g1", DeviceID: "d1", Timestamp: time.Now(), Payload: map[string]interface{}{"properties": map[string]interface{}{"v": 1}},
	}); err != nil {
		t.Fatal(err)
	}

	// Wait until live attempts exhaust and spill to DiskQueue
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if dq.Depth() == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if dq.Depth() != 1 {
		t.Fatalf("expected message to spill to DiskQueue while offline, depth=%d stats=%+v", dq.Depth(), q.State().Stats)
	}

	// Restore target and wait for replay worker
	target.setOnline(true)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if target.count() == 1 && dq.Depth() == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if target.count() != 1 || dq.Depth() != 0 {
		t.Fatalf("expected disk replay to drain queue: delivered=%d depth=%d stats=%+v", target.count(), dq.Depth(), q.State().Stats)
	}
	if q.State().Stats["diskSpilled"] != 1 || q.State().Stats["diskReplayed"] != 1 {
		t.Fatalf("unexpected disk queue stats: %+v", q.State().Stats)
	}
}
