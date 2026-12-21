// Command south-simulator is a jetlinks-edge-plugin/v2 southbound plugin that
// generates deterministic industrial waveforms and supports polling, subscribe
// push, writes, batch writes, tag validation, fault injection, and node browsing.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sync"
	"time"

	"github.com/jhzhang09/jetlinks-edge/pkg/pluginsdk"
)

func buildManifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion: pluginsdk.ProtocolVersionV2,
		Kind:       pluginsdk.KindDriver,
		Command:    "./south-simulator",
		Descriptor: pluginsdk.ExtensionDescriptor{
			Type:         "simulator",
			Name:         "Signal Simulator",
			Description:  "Zero-hardware industrial waveform generator supporting polling, subscribe push, write overrides, fault injection, and virtual node browsing.",
			Version:      "1.0.0",
			Capabilities: []string{"polling", "subscribe", "read", "write", "batch-write", "validate-tag", "browse"},
			ConnectionSchema: []pluginsdk.ConfigField{
				{Key: "seed", Label: "Random Seed", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 42},
				{Key: "faultRate", Label: "Fault Rate (0-1)", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 0, Min: pluginsdk.Float64Ptr(0), Max: pluginsdk.Float64Ptr(1), Step: pluginsdk.Float64Ptr(0.05)},
				{Key: "pushIntervalMs", Label: "Default Push Interval (ms)", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 1000, Min: pluginsdk.Float64Ptr(100), Max: pluginsdk.Float64Ptr(60000)},
			},
			TagSchema: []pluginsdk.ConfigField{
				{
					Key:          "waveform",
					Label:        "Waveform",
					Type:         pluginsdk.ConfigFieldSelect,
					DefaultValue: "sine",
					Options: []pluginsdk.ConfigOption{
						{Label: "Sine", Value: "sine"},
						{Label: "Ramp", Value: "ramp"},
						{Label: "Square", Value: "square"},
						{Label: "Random", Value: "random"},
						{Label: "Constant", Value: "constant"},
					},
				},
				{Key: "min", Label: "Min", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 0},
				{Key: "max", Label: "Max", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 100},
				{Key: "periodSec", Label: "Period (s)", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 30, Min: pluginsdk.Float64Ptr(1)},
				{Key: "initial", Label: "Initial Value", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 0},
			},
		},
	}
}

type subEntry struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type simulatorInstance struct {
	host           pluginsdk.DriverHost
	faultRate      float64
	pushIntervalMs int
	startTime      time.Time

	mu        sync.Mutex
	rng       *rand.Rand
	overrides map[string]interface{}
	subs      map[string]subEntry
	okReads   int64
	errReads  int64
	writes    int64
	lastError string
	lastTime  time.Time
	closed    bool
}

func newSimulatorInstance(cfg map[string]interface{}, host pluginsdk.DriverHost) *simulatorInstance {
	seed := int64(numFromConfig(cfg, "seed", 42))
	faultRate := numFromConfig(cfg, "faultRate", 0)
	if faultRate < 0 {
		faultRate = 0
	} else if faultRate > 1 {
		faultRate = 1
	}
	pushIntervalMs := int(numFromConfig(cfg, "pushIntervalMs", 1000))
	if pushIntervalMs < 100 {
		pushIntervalMs = 1000
	}
	return &simulatorInstance{
		host:           host,
		faultRate:      faultRate,
		pushIntervalMs: pushIntervalMs,
		startTime:      time.Now(),
		rng:            rand.New(rand.NewSource(seed)),
		overrides:      make(map[string]interface{}),
		subs:           make(map[string]subEntry),
		lastTime:       time.Now(),
	}
}

func (s *simulatorInstance) ValidateTag(tag pluginsdk.Tag) error {
	waveform := stringFromConfig(tag.Config, "waveform", "sine")
	switch waveform {
	case "sine", "ramp", "square", "random", "constant":
	default:
		return fmt.Errorf("unsupported waveform %q", waveform)
	}
	minV := numFromConfig(tag.Config, "min", 0)
	maxV := numFromConfig(tag.Config, "max", 100)
	if minV > maxV {
		return fmt.Errorf("tag %q min (%v) must be <= max (%v)", tag.Name, minV, maxV)
	}
	return nil
}

func (s *simulatorInstance) ReadTags(_ context.Context, tags []pluginsdk.Tag) ([]pluginsdk.TagValue, error) {
	now := time.Now()
	out := make([]pluginsdk.TagValue, 0, len(tags))

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tg := range tags {
		if s.faultRate > 0 && s.rng.Float64() < s.faultRate {
			s.errReads++
			s.lastError = "simulated fault"
			s.lastTime = now
			out = append(out, pluginsdk.TagValue{
				TagID:   tg.ID,
				Name:    tg.Name,
				Quality: pluginsdk.QualityBad,
				Time:    now,
				Error:   "simulated fault",
			})
			continue
		}
		key := tagKey(tg)
		var val interface{}
		if ov, exists := s.overrides[key]; exists {
			val = ov
		} else {
			val = s.generateValueLocked(tg, now)
		}
		s.okReads++
		s.lastError = ""
		s.lastTime = now
		out = append(out, pluginsdk.TagValue{
			TagID:   tg.ID,
			Name:    tg.Name,
			Value:   val,
			Quality: pluginsdk.QualityGood,
			Time:    now,
		})
	}
	return out, nil
}

func (s *simulatorInstance) generateValueLocked(tg pluginsdk.Tag, now time.Time) interface{} {
	waveform := stringFromConfig(tg.Config, "waveform", "sine")
	minV := numFromConfig(tg.Config, "min", 0)
	maxV := numFromConfig(tg.Config, "max", 100)
	period := numFromConfig(tg.Config, "periodSec", 30)
	if period <= 0 {
		period = 30
	}
	initial := numFromConfig(tg.Config, "initial", minV)
	elapsed := now.Sub(s.startTime).Seconds()
	phase := math.Mod(elapsed, period) / period

	var raw float64
	switch waveform {
	case "ramp":
		raw = minV + (maxV-minV)*phase
	case "square":
		if phase < 0.5 {
			raw = maxV
		} else {
			raw = minV
		}
	case "random":
		raw = minV + (maxV-minV)*s.rng.Float64()
	case "constant":
		raw = initial
	default: // sine
		mid := (minV + maxV) / 2
		amp := (maxV - minV) / 2
		raw = mid + amp*math.Sin(2*math.Pi*phase)
	}
	return coerceType(tg.Type, raw)
}

func coerceType(dataType string, v float64) interface{} {
	switch dataType {
	case "bool":
		return v >= 0.5
	case "int16":
		return int16(math.Round(v))
	case "uint16":
		if v < 0 {
			return uint16(0)
		}
		return uint16(math.Round(v))
	case "int32":
		return int32(math.Round(v))
	case "uint32":
		if v < 0 {
			return uint32(0)
		}
		return uint32(math.Round(v))
	case "int64":
		return int64(math.Round(v))
	case "uint64":
		if v < 0 {
			return uint64(0)
		}
		return uint64(math.Round(v))
	case "string":
		return fmt.Sprintf("%.2f", v)
	default:
		return math.Round(v*1000) / 1000
	}
}

func (s *simulatorInstance) WriteTag(_ context.Context, tag pluginsdk.Tag, value interface{}) error {
	if tag.Access == pluginsdk.AccessRO {
		return fmt.Errorf("tag %q is read-only", tag.Name)
	}
	s.mu.Lock()
	s.overrides[tagKey(tag)] = value
	s.writes++
	s.lastTime = time.Now()
	s.mu.Unlock()
	return nil
}

func (s *simulatorInstance) WriteTags(ctx context.Context, writes []pluginsdk.TagWrite) []pluginsdk.TagWriteResult {
	results := make([]pluginsdk.TagWriteResult, len(writes))
	for i, w := range writes {
		results[i].TagID = w.Tag.ID
		if err := s.WriteTag(ctx, w.Tag, w.Value); err != nil {
			results[i].Error = err.Error()
		}
	}
	return results
}

func (s *simulatorInstance) Browse(_ context.Context, nodeID string) ([]pluginsdk.NodeItem, error) {
	switch nodeID {
	case "":
		return []pluginsdk.NodeItem{
			{ID: "sensors", Name: "Sensors", Folder: true},
			{ID: "actuators", Name: "Actuators", Folder: true},
		}, nil
	case "sensors":
		return []pluginsdk.NodeItem{
			{ID: "sensors.temperature", Name: "temperature", Folder: false, Type: "float64", AccessModes: []string{"read"}, Configuration: map[string]interface{}{"waveform": "sine", "min": 20, "max": 85, "periodSec": 30}},
			{ID: "sensors.pressure", Name: "pressure", Folder: false, Type: "float64", AccessModes: []string{"read"}, Configuration: map[string]interface{}{"waveform": "ramp", "min": 1, "max": 10, "periodSec": 20}},
			{ID: "sensors.running", Name: "running", Folder: false, Type: "bool", AccessModes: []string{"read"}, Configuration: map[string]interface{}{"waveform": "square", "min": 0, "max": 1, "periodSec": 10}},
		}, nil
	case "actuators":
		return []pluginsdk.NodeItem{
			{ID: "actuators.setpoint", Name: "setpoint", Folder: false, Type: "float64", AccessModes: []string{"read", "write"}, Configuration: map[string]interface{}{"waveform": "constant", "initial": 50}},
			{ID: "actuators.valve_open", Name: "valve_open", Folder: false, Type: "bool", AccessModes: []string{"read", "write"}, Configuration: map[string]interface{}{"waveform": "constant", "initial": 0}},
		}, nil
	default:
		return nil, errors.New("unknown node id: " + nodeID)
	}
}

func (s *simulatorInstance) SyncGroup(ctx context.Context, group pluginsdk.Group, tags []pluginsdk.Tag) error {
	_ = s.RemoveGroup(ctx, group.ID)
	if group.Mode != "subscribe" || len(tags) == 0 || s.host == nil {
		return nil
	}
	intervalMs := group.IntervalMs
	if intervalMs < 100 {
		intervalMs = s.pushIntervalMs
	}
	subCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	tagCopy := make([]pluginsdk.Tag, len(tags))
	copy(tagCopy, tags)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		return errors.New("simulator instance closed")
	}
	s.subs[group.ID] = subEntry{cancel: cancel, done: done}
	s.mu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Duration(intervalMs) * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-subCtx.Done():
				return
			case <-ticker.C:
				vals, err := s.ReadTags(subCtx, tagCopy)
				if err != nil {
					continue
				}
				if err := s.host.PushValues(subCtx, group.ID, vals); err != nil {
					pluginsdk.Logf("simulator pushValues failed for %s: %v", group.ID, err)
				}
			}
		}
	}()
	return nil
}

func (s *simulatorInstance) RemoveGroup(_ context.Context, groupID string) error {
	s.mu.Lock()
	entry, ok := s.subs[groupID]
	delete(s.subs, groupID)
	s.mu.Unlock()
	if ok {
		entry.cancel()
		<-entry.done
	}
	return nil
}

func (s *simulatorInstance) Status() pluginsdk.DriverStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return pluginsdk.DriverStatus{
		Connected: !s.closed,
		LastError: s.lastError,
		LastTime:  s.lastTime,
		Stats: map[string]int64{
			"ok.read":  s.okReads,
			"err.read": s.errReads,
			"ok.write": s.writes,
		},
	}
}

func (s *simulatorInstance) Close() error {
	s.mu.Lock()
	s.closed = true
	entries := make([]subEntry, 0, len(s.subs))
	for id, e := range s.subs {
		entries = append(entries, e)
		delete(s.subs, id)
	}
	s.mu.Unlock()
	for _, e := range entries {
		e.cancel()
		<-e.done
	}
	return nil
}

func tagKey(tg pluginsdk.Tag) string {
	if tg.ID != "" {
		return tg.ID
	}
	if tg.Address != "" {
		return tg.Address
	}
	return tg.Name
}

func stringFromConfig(cfg map[string]interface{}, key, fallback string) string {
	if cfg == nil {
		return fallback
	}
	if s, ok := cfg[key].(string); ok && s != "" {
		return s
	}
	return fallback
}

func numFromConfig(cfg map[string]interface{}, key string, fallback float64) float64 {
	if cfg == nil {
		return fallback
	}
	switch v := cfg[key].(type) {
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case float64:
		return v
	default:
		return fallback
	}
}

func main() {
	printManifest := flag.Bool("print-manifest", false, "Print plugin manifest JSON and exit")
	flag.Parse()

	if *printManifest {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(buildManifest()); err != nil {
			pluginsdk.Logf("encode manifest failed: %v", err)
			os.Exit(1)
		}
		return
	}

	err := pluginsdk.ServeDriver(context.Background(), func(_ context.Context, init pluginsdk.InstanceInit, host pluginsdk.DriverHost) (pluginsdk.DriverInstance, error) {
		return newSimulatorInstance(init.Config, host), nil
	})
	if err != nil {
		pluginsdk.Logf("south-simulator exited: %v", err)
		os.Exit(1)
	}
}
