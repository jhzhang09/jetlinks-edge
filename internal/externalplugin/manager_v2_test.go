package externalplugin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func TestHelperProcessV2(t *testing.T) {
	var kind string
	for i := 0; i < len(os.Args); i++ {
		if os.Args[i] == "--v2-helper" && i+1 < len(os.Args) {
			kind = os.Args[i+1]
			break
		}
	}
	if kind == "" {
		return
	}
	if proto := os.Getenv("JETLINKS_EDGE_PLUGIN_PROTOCOL"); proto != ProtocolVersionV2 {
		fmt.Fprintf(os.Stderr, "unexpected protocol env: %q\n", proto)
		os.Exit(3)
	}
	runV2HelperServer(kind)
	os.Exit(0)
}

func runV2HelperServer(kind string) {
	type helperState struct {
		mu        sync.Mutex
		instances map[string]map[string]interface{}
		groups    map[string]map[string]bool
		bindings  map[string]map[string]core.GroupNorthAppBinding
		initCount atomic.Int64
		sentCount map[string]int64
	}
	st := &helperState{
		instances: make(map[string]map[string]interface{}),
		groups:    make(map[string]map[string]bool),
		bindings:  make(map[string]map[string]core.GroupNorthAppBinding),
		sentCount: make(map[string]int64),
	}

	var writeMu sync.Mutex
	enc := json.NewEncoder(os.Stdout)
	sendJSON := func(v interface{}) {
		writeMu.Lock()
		_ = enc.Encode(v)
		writeMu.Unlock()
	}

	var hostSeq atomic.Uint64
	var hostMu sync.Mutex
	pendingHost := make(map[uint64]chan rpcResponse)

	callHost := func(instanceID, method string, payload interface{}) (rpcResponse, error) {
		id := hostSeq.Add(1)
		rawPayload, _ := json.Marshal(payload)
		ch := make(chan rpcResponse, 1)
		hostMu.Lock()
		pendingHost[id] = ch
		hostMu.Unlock()

		sendJSON(rpcResponse{
			ID:         id,
			InstanceID: instanceID,
			HostCall:   true,
			Method:     method,
			Payload:    rawPayload,
		})

		select {
		case resp := <-ch:
			return resp, nil
		case <-time.After(5 * time.Second):
			hostMu.Lock()
			delete(pendingHost, id)
			hostMu.Unlock()
			return rpcResponse{}, fmt.Errorf("host call timeout: %s", method)
		}
	}

	handleReq := func(req rpcRequest, rawPayload json.RawMessage) {
		resp := rpcResponse{ID: req.ID, InstanceID: req.InstanceID}
		replyResult := func(v interface{}) {
			raw, _ := json.Marshal(v)
			resp.Result = raw
			sendJSON(resp)
		}
		replyErr := func(errMsg string) {
			resp.Error = errMsg
			sendJSON(resp)
		}

		switch req.Method {
		case "initInstance":
			st.initCount.Add(1)
			st.mu.Lock()
			st.instances[req.InstanceID] = map[string]interface{}{"inited": true}
			st.mu.Unlock()
			replyResult(map[string]interface{}{"ok": true})

		case "closeInstance":
			st.mu.Lock()
			delete(st.instances, req.InstanceID)
			delete(st.groups, req.InstanceID)
			delete(st.bindings, req.InstanceID)
			st.mu.Unlock()
			replyResult(map[string]interface{}{"closed": true})

		case "status":
			pid := int64(os.Getpid())
			if kind == KindDriver {
				st.mu.Lock()
				grpCount := int64(len(st.groups[req.InstanceID]))
				st.mu.Unlock()
				replyResult(core.DriverStatus{
					Connected: true,
					Stats: map[string]int64{
						"pid":       pid,
						"initCount": st.initCount.Load(),
						"groups":    grpCount,
					},
				})
				return
			}
			st.mu.Lock()
			bindCount := int64(len(st.bindings[req.InstanceID]))
			sent := st.sentCount[req.InstanceID]
			st.mu.Unlock()
			replyResult(core.NorthState{
				Connected: true,
				Stats: map[string]int64{
					"pid":      pid,
					"bindings": bindCount,
					"sent":     sent,
				},
			})

		case "validateTag":
			var p struct {
				Tag core.Tag `json:"tag"`
			}
			if err := json.Unmarshal(rawPayload, &p); err != nil {
				replyErr(err.Error())
				return
			}
			if p.Tag.Address == "" {
				replyErr("empty tag address")
				return
			}
			replyResult(map[string]interface{}{"valid": true})

		case "syncGroup":
			var p struct {
				Group core.Group `json:"group"`
			}
			_ = json.Unmarshal(rawPayload, &p)
			st.mu.Lock()
			if st.groups[req.InstanceID] == nil {
				st.groups[req.InstanceID] = map[string]bool{}
			}
			st.groups[req.InstanceID][p.Group.ID] = true
			st.mu.Unlock()
			replyResult(map[string]interface{}{"synced": true})

		case "removeGroup":
			var p struct {
				GroupID string `json:"groupId"`
			}
			_ = json.Unmarshal(rawPayload, &p)
			st.mu.Lock()
			if st.groups[req.InstanceID] != nil {
				delete(st.groups[req.InstanceID], p.GroupID)
			}
			st.mu.Unlock()
			replyResult(map[string]interface{}{"removed": true})

		case "readTags":
			var p struct {
				Tags []core.Tag `json:"tags"`
			}
			_ = json.Unmarshal(rawPayload, &p)
			out := make([]core.TagValue, len(p.Tags))
			for i, t := range p.Tags {
				out[i] = core.TagValue{
					TagID:   t.ID,
					Name:    t.Name,
					Value:   float64(os.Getpid()),
					Quality: core.QualityGood,
					Time:    time.Now(),
				}
			}
			replyResult(out)

		case "writeTag":
			replyResult(map[string]interface{}{"ok": true})

		case "writeTags":
			var p struct {
				Writes []core.TagWrite `json:"writes"`
			}
			_ = json.Unmarshal(rawPayload, &p)
			out := make([]map[string]string, len(p.Writes))
			for i, w := range p.Writes {
				item := map[string]string{"tagId": w.Tag.ID}
				if w.Tag.Access == core.AccessRO {
					item["error"] = "read only"
				}
				out[i] = item
			}
			replyResult(out)

		case "browse":
			replyResult([]core.NodeItem{
				{ID: "ns=2;s=Root", Name: "Root", Folder: true, Type: "folder"},
			})

		case "invokeFunction":
			var p struct {
				FunctionID string      `json:"functionId"`
				Inputs     interface{} `json:"inputs"`
			}
			_ = json.Unmarshal(rawPayload, &p)
			switch p.FunctionID {
			case "crash":
				os.Exit(2)
			case "triggerPush":
				hResp, err := callHost(req.InstanceID, "pushValues", map[string]interface{}{
					"groupId": "g-push",
					"values": []core.TagValue{
						{TagID: "t1", Name: "temp", Value: 42.5, Quality: core.QualityGood, Time: time.Now()},
					},
				})
				if err != nil {
					replyErr(err.Error())
					return
				}
				if hResp.Error != "" {
					replyErr(hResp.Error)
					return
				}
				replyResult(map[string]interface{}{"pushed": true})
			default:
				replyResult(map[string]interface{}{"echo": p.FunctionID, "instanceId": req.InstanceID})
			}

		case "registerBinding":
			var p struct {
				Group   core.Group                `json:"group"`
				Binding core.GroupNorthAppBinding `json:"binding"`
			}
			_ = json.Unmarshal(rawPayload, &p)
			st.mu.Lock()
			if st.bindings[req.InstanceID] == nil {
				st.bindings[req.InstanceID] = map[string]core.GroupNorthAppBinding{}
			}
			st.bindings[req.InstanceID][p.Group.ID] = p.Binding
			st.mu.Unlock()
			replyResult(map[string]interface{}{"registered": true})

		case "deregisterBinding":
			var p struct {
				Group core.Group `json:"group"`
			}
			_ = json.Unmarshal(rawPayload, &p)
			st.mu.Lock()
			if st.bindings[req.InstanceID] != nil {
				delete(st.bindings[req.InstanceID], p.Group.ID)
			}
			st.mu.Unlock()
			replyResult(map[string]interface{}{"deregistered": true})

		case "send":
			var p struct {
				Message core.NorthMessage `json:"message"`
			}
			_ = json.Unmarshal(rawPayload, &p)
			st.mu.Lock()
			st.sentCount[req.InstanceID]++
			st.mu.Unlock()
			if p.Message.Type == "trigger-command" {
				hResp, err := callHost(req.InstanceID, "executeCommand", core.NorthCommand{
					ID:      "cmd-v2",
					GroupID: p.Message.GroupID,
					Type:    "write-property",
					Payload: map[string]interface{}{"properties": map[string]interface{}{"sp": 99}},
				})
				if err != nil {
					replyErr(err.Error())
					return
				}
				if hResp.Error != "" {
					replyErr(hResp.Error)
					return
				}
			}
			replyResult(map[string]interface{}{"ok": true})

		default:
			replyErr("unknown method: " + req.Method)
		}
	}

	var wg sync.WaitGroup
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var envelope struct {
			ID         uint64          `json:"id"`
			InstanceID string          `json:"instanceId,omitempty"`
			HostCall   bool            `json:"hostCall,omitempty"`
			Method     string          `json:"method,omitempty"`
			Payload    json.RawMessage `json:"payload,omitempty"`
			Result     json.RawMessage `json:"result,omitempty"`
			Error      string          `json:"error,omitempty"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &envelope); err != nil {
			continue
		}
		if envelope.HostCall {
			hostMu.Lock()
			ch := pendingHost[envelope.ID]
			delete(pendingHost, envelope.ID)
			hostMu.Unlock()
			if ch != nil {
				ch <- rpcResponse{
					ID:         envelope.ID,
					InstanceID: envelope.InstanceID,
					HostCall:   true,
					Result:     envelope.Result,
					Error:      envelope.Error,
				}
			}
			continue
		}
		req := rpcRequest{
			ID:         envelope.ID,
			InstanceID: envelope.InstanceID,
			Method:     envelope.Method,
		}
		payload := envelope.Payload
		wg.Add(1)
		go func() {
			defer wg.Done()
			handleReq(req, payload)
		}()
	}
	wg.Wait()
}

func setupV2HelperManifest(t *testing.T, dir, kind, pluginType string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapperPath := filepath.Join(dir, "helper-"+kind+".sh")
	script := fmt.Sprintf("#!/bin/sh\nexec %q -test.run='^TestHelperProcessV2$' -- \"$@\"\n", exe)
	if err := os.WriteFile(wrapperPath, []byte(script), 0750); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]interface{}{
		"apiVersion": ProtocolVersionV2,
		"kind":       kind,
		"command":    "./" + filepath.Base(wrapperPath),
		"args":       []string{"--v2-helper", kind},
		"descriptor": map[string]interface{}{
			"type":        pluginType,
			"name":        "V2 " + kind,
			"version":     "2.0.0",
			"description": "Multiplexed V2 test plugin",
		},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, pluginType+".json"), data, 0640); err != nil {
		t.Fatal(err)
	}
}

func TestV2DriverPoolMultiplexesInstancesAndSupportsAllCapabilities(t *testing.T) {
	dir := t.TempDir()
	setupV2HelperManifest(t, dir, KindDriver, "v2-test-driver")

	drivers := core.NewDriverRegistry()
	north := core.NewNorthRegistry()
	mgr := NewManager(dir, drivers, north)
	defer mgr.Close()

	changes, err := mgr.Reload()
	if err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	if len(mgr.Errors()) != 0 {
		t.Fatalf("unexpected load errors: %v", mgr.Errors())
	}
	if !reflect.DeepEqual(changes.DriverTypes, []string{"v2-test-driver"}) {
		t.Fatalf("unexpected driver changes: %+v", changes)
	}

	d1, err := drivers.CreateLifecycle(context.Background(), "v2-test-driver", core.DriverConfig{GroupID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := drivers.CreateLifecycle(context.Background(), "v2-test-driver", core.DriverConfig{GroupID: "c2"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = d2.Disconnect()
		_ = d1.Disconnect()
	}()

	if err := d1.Connect(context.Background()); err != nil {
		t.Fatalf("d1 connect failed: %v", err)
	}
	if err := d2.Connect(context.Background()); err != nil {
		t.Fatalf("d2 connect failed: %v", err)
	}

	pid1 := d1.Status().Stats["pid"]
	pid2 := d2.Status().Stats["pid"]
	if pid1 <= 0 || pid1 != pid2 {
		t.Fatalf("expected shared v2 PID across d1 & d2, got pid1=%d pid2=%d", pid1, pid2)
	}

	// ValidateTag
	if err := d1.(core.TagValidator).ValidateTag(core.Tag{ID: "t1", Address: "40001"}); err != nil {
		t.Fatalf("expected valid tag, got %v", err)
	}
	if err := d1.(core.TagValidator).ValidateTag(core.Tag{ID: "bad"}); err == nil {
		t.Fatal("expected ValidateTag to fail on empty address")
	}

	// GroupSyncer
	gs := d1.(core.GroupSyncer)
	if err := gs.SyncGroup(context.Background(), &core.Group{ID: "g1"}, []*core.Tag{{ID: "t1", Address: "40001"}}); err != nil {
		t.Fatalf("SyncGroup failed: %v", err)
	}
	if d1.Status().Stats["groups"] != 1 {
		t.Fatalf("expected 1 synced group, got %+v", d1.Status().Stats)
	}

	// ReadTags / WriteTag / WriteTags / Browse
	vals, err := d1.(core.TagReader).ReadTags(context.Background(), []core.Tag{{ID: "t1", Name: "temp"}})
	if err != nil || len(vals) != 1 || int64(vals[0].Value.(float64)) != pid1 {
		t.Fatalf("unexpected ReadTags result: vals=%+v err=%v", vals, err)
	}
	if err := d1.(core.TagWriter).WriteTag(context.Background(), core.Tag{ID: "t1"}, 123); err != nil {
		t.Fatalf("WriteTag failed: %v", err)
	}
	wRes := d1.(core.BatchTagWriter).WriteTags(context.Background(), []core.TagWrite{
		{Tag: core.Tag{ID: "w1", Access: core.AccessRW}, Value: 1},
		{Tag: core.Tag{ID: "w2", Access: core.AccessRO}, Value: 2},
	})
	if len(wRes) != 2 || wRes[0].Error != nil || wRes[1].Error == nil {
		t.Fatalf("unexpected WriteTags results: %+v", wRes)
	}
	nodes, err := d1.(core.NodeBrowser).Browse(context.Background(), "")
	if err != nil || len(nodes) != 1 || nodes[0].ID != "ns=2;s=Root" {
		t.Fatalf("unexpected Browse result: nodes=%+v err=%v", nodes, err)
	}

	// DataPusher via hostCall triggerPush
	pushCh := make(chan string, 2)
	d2.(core.DataPusher).SetPushHandler(func(gid string, vs []core.TagValue) {
		if len(vs) > 0 && gid == "g-push" {
			pushCh <- gid
		}
	})
	if _, err := d2.(core.FunctionInvoker).InvokeFunction(context.Background(), "triggerPush", nil); err != nil {
		t.Fatalf("InvokeFunction triggerPush failed: %v", err)
	}
	select {
	case gid := <-pushCh:
		if gid != "g-push" {
			t.Fatalf("unexpected push group %q", gid)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for v2 pushValues host call")
	}

	// RemoveGroup
	if err := gs.RemoveGroup(context.Background(), "g1"); err != nil {
		t.Fatalf("RemoveGroup failed: %v", err)
	}

	// Process crash recovery: crash shared child process and verify transparent restart + re-init
	_, _ = d2.(core.FunctionInvoker).InvokeFunction(context.Background(), "crash", nil)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !d1.Status().Connected {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	valsAfter, err := d1.(core.TagReader).ReadTags(context.Background(), []core.Tag{{ID: "t1", Name: "temp"}})
	if err != nil || len(valsAfter) != 1 {
		t.Fatalf("expected recovery after crash, got vals=%+v err=%v", valsAfter, err)
	}
	newPID := int64(valsAfter[0].Value.(float64))
	if newPID <= 0 || newPID == pid1 {
		t.Fatalf("expected restarted process with new PID (old=%d new=%d)", pid1, newPID)
	}
}

func TestV2NorthPoolMultiplexesBindingsAndHostCalls(t *testing.T) {
	dir := t.TempDir()
	setupV2HelperManifest(t, dir, KindNorth, "v2-test-north")

	drivers := core.NewDriverRegistry()
	north := core.NewNorthRegistry()
	mgr := NewManager(dir, drivers, north)
	defer mgr.Close()

	changes, err := mgr.Reload()
	if err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	if !reflect.DeepEqual(changes.NorthTypes, []string{"v2-test-north"}) {
		t.Fatalf("unexpected north changes: %+v", changes)
	}

	var cmdCount1, cmdCount2 atomic.Int64
	n1, err := north.CreateMessageHandler(context.Background(), "v2-test-north", core.NorthAppConfig{
		Config: map[string]interface{}{"appId": "app-1"},
		CommandExecutor: func(_ context.Context, cmd core.NorthCommand) (core.NorthCommandReply, error) {
			cmdCount1.Add(1)
			return core.NorthCommandReply{ID: cmd.ID, Message: "from-n1"}, nil
		},
	})
	if err != nil {
		t.Fatalf("create n1 failed: %v", err)
	}
	defer func() { _ = n1.(core.NorthLifecycle).Close() }()

	n2, err := north.CreateMessageHandler(context.Background(), "v2-test-north", core.NorthAppConfig{
		Config: map[string]interface{}{"appId": "app-2"},
		CommandExecutor: func(_ context.Context, cmd core.NorthCommand) (core.NorthCommandReply, error) {
			cmdCount2.Add(1)
			return core.NorthCommandReply{ID: cmd.ID, Message: "from-n2"}, nil
		},
	})
	if err != nil {
		t.Fatalf("create n2 failed: %v", err)
	}
	defer func() { _ = n2.(core.NorthLifecycle).Close() }()

	pid1 := n1.(core.NorthStateReporter).State().Stats["pid"]
	pid2 := n2.(core.NorthStateReporter).State().Stats["pid"]
	if pid1 <= 0 || pid1 != pid2 {
		t.Fatalf("expected shared v2 PID across n1 & n2, got pid1=%d pid2=%d", pid1, pid2)
	}

	g := &core.Group{ID: "g-1", Name: "G1"}
	binding := core.GroupNorthAppBinding{GroupID: "g-1", NorthAppID: "app-1", Config: map[string]interface{}{"topic": "/a/b"}}
	if !n1.(core.BindingAwareNorth).RegisterBinding(g, binding) {
		t.Fatal("RegisterBinding failed")
	}
	if n1.(core.NorthStateReporter).State().Stats["bindings"] != 1 {
		t.Fatalf("expected bindings=1 on n1, got %+v", n1.(core.NorthStateReporter).State().Stats)
	}

	// Send on n2 triggers executeCommand hostCall routed exclusively to n2
	if err := n2.OnMessage(context.Background(), core.NorthMessage{
		GroupID:       "g-1",
		Type:          "trigger-command",
		BindingConfig: map[string]interface{}{"topic": "/custom"},
		Payload:       map[string]interface{}{"properties": map[string]interface{}{"v": 1}},
	}); err != nil {
		t.Fatalf("n2 OnMessage failed: %v", err)
	}
	if cmdCount2.Load() != 1 || cmdCount1.Load() != 0 {
		t.Fatalf("expected hostCall routed to n2 only, got n1=%d n2=%d", cmdCount1.Load(), cmdCount2.Load())
	}

	n1.(core.BindingAwareNorth).DeregisterBinding(g, binding)
	if n1.(core.NorthStateReporter).State().Stats["bindings"] != 0 {
		t.Fatalf("expected bindings=0 after DeregisterBinding, got %+v", n1.(core.NorthStateReporter).State().Stats)
	}
}
