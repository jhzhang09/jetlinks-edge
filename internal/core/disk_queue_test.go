package core

import (
	"context"
	"os"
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
	mu     sync.Mutex
	online bool
	msgs   []NorthMessage
	errMsg error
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

type orderNorth struct {
	mu   sync.Mutex
	seqs []float64
}

func (n *orderNorth) OnMessage(_ context.Context, msg NorthMessage) error {
	seq, ok := queueTestSeq(msg)
	if !ok {
		return nil
	}
	n.mu.Lock()
	n.seqs = append(n.seqs, seq)
	n.mu.Unlock()
	return nil
}

func queueTestSeq(msg NorthMessage) (float64, bool) {
	switch seq := msg.Payload["seq"].(type) {
	case float64:
		return seq, true
	case int:
		return float64(seq), true
	default:
		return 0, false
	}
}

func (n *orderNorth) State() *NorthState { return &NorthState{Connected: true} }

func (n *orderNorth) snapshot() []float64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := append([]float64(nil), n.seqs...)
	return out
}

func TestQueuedNorthReplaysDiskBeforeLive(t *testing.T) {
	dq, err := OpenDiskQueue(filepath.Join(t.TempDir(), "order.db"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := dq.Enqueue(NorthMessage{Payload: map[string]interface{}{"seq": 1}}); err != nil {
		t.Fatal(err)
	}
	target := &orderNorth{}
	q := newQueuedNorthWithDisk(context.Background(), target, dq, 20*time.Millisecond)
	defer func() { _ = q.Close() }()
	if err := q.OnMessage(context.Background(), NorthMessage{Payload: map[string]interface{}{"seq": 2}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(target.snapshot()) >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	got := target.snapshot()
	if len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("live message overtook disk backlog: %+v", got)
	}
}

type ctxBlockNorth struct {
	once    sync.Once
	started chan struct{}
}

func (n *ctxBlockNorth) OnMessage(ctx context.Context, _ NorthMessage) error {
	n.once.Do(func() { close(n.started) })
	<-ctx.Done()
	return ctx.Err()
}

func (n *ctxBlockNorth) State() *NorthState { return &NorthState{Connected: true} }

func TestQueuedNorthCloseDrainsInflightAndChannel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drain.db")
	dq, err := OpenDiskQueue(path, 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	target := &ctxBlockNorth{started: make(chan struct{})}
	q := newQueuedNorthWithDisk(context.Background(), target, dq, time.Second)
	if err := q.OnMessage(context.Background(), NorthMessage{GroupID: "a", Payload: map[string]interface{}{"seq": 1}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-target.started:
	case <-time.After(2 * time.Second):
		t.Fatal("delivery did not start")
	}
	if err := q.OnMessage(context.Background(), NorthMessage{GroupID: "b", Payload: map[string]interface{}{"seq": 2}}); err != nil {
		t.Fatal(err)
	}
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDiskQueue(path, 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	batch, err := reopened.PeekBatch(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch) != 2 || batch[0].Message.Payload["seq"] != float64(1) || batch[1].Message.Payload["seq"] != float64(2) {
		t.Fatalf("close did not keep FIFO, got %+v", batch)
	}
}

func TestDiskQueuePeekDropsLeadingCorruptRows(t *testing.T) {
	q, err := OpenDiskQueue(filepath.Join(t.TempDir(), "corrupt.db"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	for i := 0; i < 32; i++ {
		if _, err := q.db.Exec(
			`INSERT INTO queued_messages (payload, size_bytes, created_at) VALUES (?, ?, ?)`,
			[]byte("{"), 1, time.Now().UnixMilli(),
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Enqueue(NorthMessage{GroupID: "ok"}); err != nil {
		t.Fatal(err)
	}
	batch, err := q.PeekBatch(32)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch) != 1 || batch[0].Message.GroupID != "ok" {
		t.Fatalf("PeekBatch = %+v, want the valid row", batch)
	}
	if q.Depth() != 1 {
		t.Fatalf("corrupt rows still queued, depth=%d", q.Depth())
	}
}

func TestQueueFileForAppDoesNotCollideLossyIDs(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "plant_1.db")
	if err := os.WriteFile(legacy, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, warned := queueFileForApp(dir, "plant.1")
	if path == legacy {
		t.Fatal("lossy id reused the sanitized filename")
	}
	if warned != legacy {
		t.Fatalf("legacy warning = %q, want %q", warned, legacy)
	}
	safe, warnedSafe := queueFileForApp(dir, "plant_1")
	if safe != filepath.Join(dir, "plant_1.db") || warnedSafe != "" {
		t.Fatalf("safe id path=%q warning=%q", safe, warnedSafe)
	}
}

func TestDiskQueueSummaryClearAndQueuedNorthFlush(t *testing.T) {
	dq, err := OpenDiskQueue(filepath.Join(t.TempDir(), "ops.db"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := dq.Enqueue(NorthMessage{GroupID: "g1", DeviceID: "d1", Type: "property-report", Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := dq.Enqueue(NorthMessage{GroupID: "g1", DeviceID: "d2", Type: "property-report", Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}

	target := &toggleFailNorth{online: false, errMsg: context.DeadlineExceeded}
	q := newQueuedNorthWithDisk(context.Background(), target, dq, 30*time.Second)
	defer func() { _ = q.Close() }()

	snap := q.InspectQueue("app-1", 10)
	if !snap.DiskEnabled || snap.DiskDepth != 2 || snap.OldestAt == nil || snap.NewestAt == nil || len(snap.Items) != 2 {
		t.Fatalf("unexpected queue snapshot: %+v", snap)
	}
	if snap.Items[0].DeviceID != "d1" || snap.Items[1].DeviceID != "d2" {
		t.Fatalf("unexpected preview order: %+v", snap.Items)
	}

	// Bring online and manually flush immediately (without waiting for 30s replay interval).
	target.setOnline(true)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	res, err := q.FlushQueue(ctx)
	if err != nil {
		t.Fatalf("FlushQueue: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("FlushQueue waited too long (%v), expected immediate wake", time.Since(start))
	}
	if !res.Connected || res.Remaining != 0 || q.diskReplayed.Load() != 2 || dq.Depth() != 0 {
		t.Fatalf("unexpected flush result: %+v diskReplayed=%d depth=%d", res, q.diskReplayed.Load(), dq.Depth())
	}

	// Enqueue one more message and clear directly.
	if err := dq.Enqueue(NorthMessage{GroupID: "g1", DeviceID: "d3", Type: "property-report"}); err != nil {
		t.Fatal(err)
	}
	cleared, err := q.ClearQueue()
	if err != nil || cleared != 1 || dq.Depth() != 0 {
		t.Fatalf("ClearQueue got (%d, %v), depth=%d", cleared, err, dq.Depth())
	}
}

func TestDiskQueueLargePrefixEvictionAndStatsParity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large-evict.db")
	// Use a cap large enough for 1200 tiny rows, then force evicting >1000 rows in one enqueue.
	const tinyCount = 1200
	tiny := NorthMessage{GroupID: "g", Type: "p"}
	qProbe, err := OpenDiskQueue(filepath.Join(t.TempDir(), "probe.db"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	_ = qProbe.Enqueue(tiny)
	tinySize := qProbe.Bytes()
	_ = qProbe.Close()

	capBytes := tinySize*tinyCount + 10
	q, err := OpenDiskQueue(path, capBytes)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()

	for i := 0; i < tinyCount; i++ {
		if err := q.Enqueue(tiny); err != nil {
			t.Fatalf("enqueue %d failed: %v", i, err)
		}
	}

	assertParity := func(step string) {
		t.Helper()
		gotDepth, gotBytes := q.Stats()
		var sqlDepth, sqlBytes int64
		if err := q.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM queued_messages`).Scan(&sqlDepth, &sqlBytes); err != nil {
			t.Fatal(err)
		}
		if gotDepth != sqlDepth || gotBytes != sqlBytes {
			t.Fatalf("%s: stats mismatch mem=(%d,%d) sql=(%d,%d)", step, gotDepth, gotBytes, sqlDepth, sqlBytes)
		}
	}
	assertParity("after fill")

	// Enqueue a big payload that forces evicting >1000 tiny messages at once.
	bigPayload := make([]byte, int(tinySize*1100))
	for i := range bigPayload {
		bigPayload[i] = 'a'
	}
	big := NorthMessage{GroupID: "big", Type: "p", Payload: map[string]interface{}{"blob": string(bigPayload)}}
	if err := q.Enqueue(big); err != nil {
		t.Fatalf("big enqueue failed: %v", err)
	}
	assertParity("after big eviction")

	batch, err := q.PeekBatch(200)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, 0, len(batch)*2)
	for _, r := range batch {
		ids = append(ids, r.ID, r.ID) // duplicate IDs should not double-subtract
	}
	if err := q.Ack(ids); err != nil {
		t.Fatal(err)
	}
	assertParity("after duplicate ack")
	if err := q.Ack([]int64{999999, 999998}); err != nil {
		t.Fatal(err)
	}
	assertParity("after nonexistent ack")

	if _, err := q.Clear(); err != nil {
		t.Fatal(err)
	}
	assertParity("after clear")
}
