package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jhzhang09/jetlinks-edge/pkg/pluginsdk"
)

type captureHost struct {
	mu      sync.Mutex
	batches []pluginsdk.TagValue
	ch      chan struct{}
}

func (c *captureHost) PushValues(_ context.Context, _ string, values []pluginsdk.TagValue) error {
	c.mu.Lock()
	c.batches = append(c.batches, values...)
	c.mu.Unlock()
	select {
	case c.ch <- struct{}{}:
	default:
	}
	return nil
}

func TestSimulatorWaveformsWriteAndBrowse(t *testing.T) {
	sim := newSimulatorInstance(map[string]interface{}{"seed": 7, "faultRate": 0}, nil)
	defer func() { _ = sim.Close() }()

	if err := sim.ValidateTag(pluginsdk.Tag{Name: "bad", Config: map[string]interface{}{"waveform": "triangle"}}); err == nil {
		t.Fatal("expected error for unsupported waveform")
	}
	if err := sim.ValidateTag(pluginsdk.Tag{Name: "range", Config: map[string]interface{}{"waveform": "sine", "min": 50, "max": 10}}); err == nil {
		t.Fatal("expected error when min > max")
	}

	tags := []pluginsdk.Tag{
		{ID: "t1", Name: "temp", Type: "float64", Access: pluginsdk.AccessRO, Config: map[string]interface{}{"waveform": "sine", "min": 20, "max": 80, "periodSec": 10}},
		{ID: "t2", Name: "const", Type: "int32", Access: pluginsdk.AccessRW, Config: map[string]interface{}{"waveform": "constant", "initial": 15}},
	}
	vals, err := sim.ReadTags(context.Background(), tags)
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if len(vals) != 2 || vals[0].Quality != pluginsdk.QualityGood || vals[1].Value != int32(15) {
		t.Fatalf("unexpected values: %+v", vals)
	}

	results := sim.WriteTags(context.Background(), []pluginsdk.TagWrite{
		{Tag: tags[0], Value: 99},
		{Tag: tags[1], Value: 77},
	})
	if results[0].Error == "" || results[1].Error != "" {
		t.Fatalf("unexpected batch write results: %+v", results)
	}

	vals, _ = sim.ReadTags(context.Background(), tags[1:])
	if vals[0].Value != 77 {
		t.Fatalf("expected override value 77, got %v", vals[0].Value)
	}

	root, err := sim.Browse(context.Background(), "")
	if err != nil || len(root) != 2 {
		t.Fatalf("unexpected root browse: %+v, err=%v", root, err)
	}
	children, err := sim.Browse(context.Background(), "sensors")
	if err != nil || len(children) == 0 {
		t.Fatalf("unexpected sensors browse: %+v, err=%v", children, err)
	}
}

func TestSimulatorSubscribePushAndFaultInjection(t *testing.T) {
	host := &captureHost{ch: make(chan struct{}, 2)}
	sim := newSimulatorInstance(map[string]interface{}{"seed": 1, "faultRate": 1}, host)
	defer func() { _ = sim.Close() }()

	group := pluginsdk.Group{ID: "g-sub", Mode: "subscribe", IntervalMs: 100}
	tags := []pluginsdk.Tag{{ID: "t1", Name: "sig", Type: "float64", Config: map[string]interface{}{"waveform": "random"}}}
	if err := sim.SyncGroup(context.Background(), group, tags); err != nil {
		t.Fatalf("SyncGroup: %v", err)
	}

	select {
	case <-host.ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pushed values")
	}
	if err := sim.RemoveGroup(context.Background(), group.ID); err != nil {
		t.Fatalf("RemoveGroup: %v", err)
	}

	host.mu.Lock()
	defer host.mu.Unlock()
	if len(host.batches) == 0 || host.batches[0].Quality != pluginsdk.QualityBad {
		t.Fatalf("expected bad quality fault value, got %+v", host.batches)
	}
}
