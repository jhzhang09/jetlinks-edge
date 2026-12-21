package pluginsdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

type testDriver struct {
	id   string
	host DriverHost

	mu     sync.Mutex
	closed bool
	values map[string]interface{}
}

func (d *testDriver) ReadTags(_ context.Context, tags []Tag) ([]TagValue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]TagValue, 0, len(tags))
	for _, tg := range tags {
		out = append(out, TagValue{
			TagID:   tg.ID,
			Name:    tg.Name,
			Value:   d.values[tg.ID],
			Quality: QualityGood,
			Time:    time.Now(),
		})
	}
	return out, nil
}

func (d *testDriver) WriteTag(_ context.Context, tag Tag, value interface{}) error {
	if tag.Access == AccessRO {
		return errors.New("read-only tag")
	}
	d.mu.Lock()
	d.values[tag.ID] = value
	d.mu.Unlock()
	return nil
}

func (d *testDriver) SyncGroup(ctx context.Context, g Group, _ []Tag) error {
	if g.Mode == "subscribe" {
		return d.host.PushValues(ctx, g.ID, []TagValue{{
			TagID:   "t-push",
			Name:    "pushed",
			Value:   99,
			Quality: QualityGood,
			Time:    time.Now(),
		}})
	}
	return nil
}

func (d *testDriver) RemoveGroup(_ context.Context, _ string) error { return nil }

func (d *testDriver) Status() DriverStatus {
	return DriverStatus{Connected: true, LastTime: time.Now(), Stats: map[string]int64{"ok": 1}}
}

func (d *testDriver) Close() error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	return nil
}

func TestServeDriverIOMultiplexAndPush(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		mu      sync.Mutex
		created = map[string]*testDriver{}
	)
	done := make(chan error, 1)
	go func() {
		done <- ServeDriverIO(ctx, inR, outW, func(_ context.Context, init InstanceInit, host DriverHost) (DriverInstance, error) {
			d := &testDriver{id: init.InstanceID, host: host, values: map[string]interface{}{"t1": float64(42)}}
			mu.Lock()
			created[init.InstanceID] = d
			mu.Unlock()
			return d, nil
		})
	}()

	enc := json.NewEncoder(inW)
	sc := bufio.NewScanner(outR)

	send := func(frame map[string]interface{}) map[string]interface{} {
		t.Helper()
		if err := enc.Encode(frame); err != nil {
			t.Fatalf("encode: %v", err)
		}
		if !sc.Scan() {
			t.Fatalf("unexpected EOF reading response: %v", sc.Err())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return resp
	}

	// Init two instances in one multiplexed server.
	for i, id := range []string{"drv-a", "drv-b"} {
		resp := send(map[string]interface{}{
			"id":         i + 1,
			"instanceId": id,
			"method":     "initInstance",
			"payload":    map[string]interface{}{"instanceId": id},
		})
		if errStr, _ := resp["error"].(string); errStr != "" {
			t.Fatalf("init %s failed: %s", id, errStr)
		}
	}

	// Write to drv-a and confirm drv-b stays isolated.
	resp := send(map[string]interface{}{
		"id":         3,
		"instanceId": "drv-a",
		"method":     "writeTag",
		"payload": map[string]interface{}{
			"tag":   map[string]interface{}{"id": "t1", "access": "rw"},
			"value": 123,
		},
	})
	if errStr, _ := resp["error"].(string); errStr != "" {
		t.Fatalf("writeTag failed: %s", errStr)
	}

	resp = send(map[string]interface{}{
		"id":         4,
		"instanceId": "drv-b",
		"method":     "readTags",
		"payload":    map[string]interface{}{"tags": []map[string]interface{}{{"id": "t1", "name": "temp"}}},
	})
	items := resp["result"].([]interface{})
	if got := items[0].(map[string]interface{})["value"].(float64); got != 42 {
		t.Fatalf("expected drv-b isolated value 42, got %v", got)
	}

	// syncGroup triggers outbound hostCall pushValues.
	if err := enc.Encode(map[string]interface{}{
		"id":         5,
		"instanceId": "drv-a",
		"method":     "syncGroup",
		"payload": map[string]interface{}{
			"group": map[string]interface{}{"id": "g-1", "mode": "subscribe"},
			"tags":  []interface{}{},
		},
	}); err != nil {
		t.Fatalf("encode syncGroup: %v", err)
	}

	if !sc.Scan() {
		t.Fatalf("expected pushValues hostCall frame")
	}
	var hostReq map[string]interface{}
	if err := json.Unmarshal(sc.Bytes(), &hostReq); err != nil {
		t.Fatalf("decode hostCall: %v", err)
	}
	if hostReq["hostCall"] != true || hostReq["method"] != "pushValues" || hostReq["instanceId"] != "drv-a" {
		t.Fatalf("unexpected hostCall frame: %+v", hostReq)
	}
	if err := enc.Encode(map[string]interface{}{
		"id":         hostReq["id"],
		"instanceId": hostReq["instanceId"],
		"hostCall":   true,
		"result":     map[string]interface{}{"accepted": 1},
	}); err != nil {
		t.Fatalf("encode hostCall reply: %v", err)
	}
	if !sc.Scan() {
		t.Fatalf("expected syncGroup response")
	}
	var syncResp map[string]interface{}
	if err := json.Unmarshal(sc.Bytes(), &syncResp); err != nil {
		t.Fatalf("decode syncGroup response: %v", err)
	}
	if errStr, _ := syncResp["error"].(string); errStr != "" {
		t.Fatalf("syncGroup failed: %s", errStr)
	}

	// Close input pipe and confirm clean teardown.
	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("ServeDriverIO returned error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for id, d := range created {
		d.mu.Lock()
		closed := d.closed
		d.mu.Unlock()
		if !closed {
			t.Fatalf("instance %s was not closed on shutdown", id)
		}
	}
}

type testNorth struct {
	host NorthHost
}

func (n *testNorth) Send(ctx context.Context, msg NorthMessage) error {
	_, exists, err := n.host.GroupStatus(ctx, msg.GroupID)
	if err != nil {
		return err
	}
	if !exists {
		return errors.New("group missing")
	}
	reply, err := n.host.ExecuteCommand(ctx, NorthCommand{ID: "c1", GroupID: msg.GroupID, Type: "read-property"})
	if err != nil {
		return err
	}
	if reply.Code != 0 {
		return errors.New(reply.Message)
	}
	return nil
}

func (n *testNorth) State() NorthState { return NorthState{Connected: true} }
func (n *testNorth) Close() error      { return nil }

func TestServeNorthIOHostCalls(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	done := make(chan error, 1)
	go func() {
		done <- ServeNorthIO(context.Background(), inR, outW, func(_ context.Context, _ InstanceInit, host NorthHost) (NorthInstance, error) {
			return &testNorth{host: host}, nil
		})
	}()

	enc := json.NewEncoder(inW)
	sc := bufio.NewScanner(outR)

	_ = enc.Encode(map[string]interface{}{
		"id":         1,
		"instanceId": "n-1",
		"method":     "initInstance",
		"payload":    map[string]interface{}{"instanceId": "n-1", "appId": "app-1"},
	})
	if !sc.Scan() {
		t.Fatalf("expected initInstance reply")
	}

	_ = enc.Encode(map[string]interface{}{
		"id":         2,
		"instanceId": "n-1",
		"method":     "send",
		"payload":    map[string]interface{}{"message": map[string]interface{}{"groupId": "g-1"}},
	})

	// Reply to groupStatus host call.
	if !sc.Scan() {
		t.Fatalf("expected groupStatus hostCall")
	}
	var hc1 map[string]interface{}
	_ = json.Unmarshal(sc.Bytes(), &hc1)
	if hc1["method"] != "groupStatus" {
		t.Fatalf("expected groupStatus, got %+v", hc1)
	}
	_ = enc.Encode(map[string]interface{}{
		"id":         hc1["id"],
		"instanceId": hc1["instanceId"],
		"hostCall":   true,
		"result":     map[string]interface{}{"exists": true, "status": map[string]interface{}{"connected": true}},
	})

	// Reply to executeCommand host call.
	if !sc.Scan() {
		t.Fatalf("expected executeCommand hostCall")
	}
	var hc2 map[string]interface{}
	_ = json.Unmarshal(sc.Bytes(), &hc2)
	if hc2["method"] != "executeCommand" {
		t.Fatalf("expected executeCommand, got %+v", hc2)
	}
	_ = enc.Encode(map[string]interface{}{
		"id":         hc2["id"],
		"instanceId": hc2["instanceId"],
		"hostCall":   true,
		"result":     map[string]interface{}{"id": "c1", "code": 0},
	})

	if !sc.Scan() {
		t.Fatalf("expected send response")
	}
	var sendResp map[string]interface{}
	_ = json.Unmarshal(sc.Bytes(), &sendResp)
	if errStr, _ := sendResp["error"].(string); errStr != "" {
		t.Fatalf("send failed: %s", errStr)
	}

	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("ServeNorthIO returned error: %v", err)
	}
}
