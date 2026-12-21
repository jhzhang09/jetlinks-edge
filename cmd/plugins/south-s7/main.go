// Command south-s7 is a jetlinks-edge-plugin/v2 southbound driver plugin for
// Siemens S7 PLCs (S7-200 Smart / S7-300 / S7-400 / S7-1200 / S7-1500) over
// ISO-on-TCP (RFC 1006).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jhzhang09/jetlinks-edge/pkg/pluginsdk"
)

func buildManifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion: pluginsdk.ProtocolVersionV2,
		Kind:       pluginsdk.KindDriver,
		Command:    "./south-s7",
		Descriptor: pluginsdk.ExtensionDescriptor{
			Type:         "siemens-s7",
			Name:         "Siemens S7 (ISO-on-TCP)",
			Description:  "Pure-Go Siemens S7 PLC driver supporting DB/M/I/Q areas, PDU chunking, batch writes, and TSAP overrides.",
			Version:      "1.0.0",
			Capabilities: []string{"polling", "read", "write", "batch-write", "validate-tag"},
			ConnectionSchema: []pluginsdk.ConfigField{
				{Key: "host", Label: "PLC Host", Type: pluginsdk.ConfigFieldText, Required: true, Placeholder: "192.168.1.10"},
				{Key: "port", Label: "TCP Port", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 102, Min: pluginsdk.Float64Ptr(1), Max: pluginsdk.Float64Ptr(65535)},
				{Key: "rack", Label: "Rack", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 0, Min: pluginsdk.Float64Ptr(0), Max: pluginsdk.Float64Ptr(7)},
				{Key: "slot", Label: "Slot", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 1, Min: pluginsdk.Float64Ptr(0), Max: pluginsdk.Float64Ptr(31)},
				{
					Key:          "connType",
					Label:        "Connection Type",
					Type:         pluginsdk.ConfigFieldSelect,
					DefaultValue: 1,
					Options: []pluginsdk.ConfigOption{
						{Label: "PG (1)", Value: 1},
						{Label: "OP (2)", Value: 2},
						{Label: "S7 Basic (3)", Value: 3},
					},
				},
				{Key: "localTsap", Label: "Local TSAP (hex)", Type: pluginsdk.ConfigFieldText, Placeholder: "Optional e.g. 0100"},
				{Key: "remoteTsap", Label: "Remote TSAP (hex)", Type: pluginsdk.ConfigFieldText, Placeholder: "Optional e.g. 0101"},
				{Key: "pduSize", Label: "PDU Size", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 480, Min: pluginsdk.Float64Ptr(240), Max: pluginsdk.Float64Ptr(960)},
				{Key: "timeoutSec", Label: "Timeout (s)", Type: pluginsdk.ConfigFieldNumber, DefaultValue: 5, Min: pluginsdk.Float64Ptr(1), Max: pluginsdk.Float64Ptr(60)},
			},
			TagSchema: []pluginsdk.ConfigField{
				{Key: "address", Label: "S7 Address", Type: pluginsdk.ConfigFieldText, Placeholder: "DB1.DBD0 / DB1.DBX0.0 / MW10"},
				{Key: "stringLength", Label: "String Length", Type: pluginsdk.ConfigFieldNumber, Min: pluginsdk.Float64Ptr(1), Max: pluginsdk.Float64Ptr(254)},
			},
		},
	}
}

type s7DriverInstance struct {
	client *s7Client

	mu        sync.RWMutex
	lastError string
	lastTime  time.Time
	okReads   int64
	errReads  int64
	okWrites  int64
	errWrites int64
}

func newS7DriverInstance(cfg map[string]interface{}) (*s7DriverInstance, error) {
	host := strings.TrimSpace(strFromConfig(cfg, "host"))
	if host == "" {
		return nil, errors.New("config.host is required")
	}
	localTSAP, _, err := parseTSAP(strFromConfig(cfg, "localTsap"))
	if err != nil {
		return nil, err
	}
	remoteTSAP, _, err := parseTSAP(strFromConfig(cfg, "remoteTsap"))
	if err != nil {
		return nil, err
	}
	timeoutSec := intFromConfig(cfg, "timeoutSec", 5)
	if timeoutSec <= 0 {
		timeoutSec = 5
	}
	client := newS7Client(s7Config{
		Host:       host,
		Port:       intFromConfig(cfg, "port", 102),
		Rack:       intFromConfig(cfg, "rack", 0),
		Slot:       intFromConfig(cfg, "slot", 1),
		ConnType:   intFromConfig(cfg, "connType", 1),
		LocalTSAP:  localTSAP,
		RemoteTSAP: remoteTSAP,
		PDUSize:    intFromConfig(cfg, "pduSize", 480),
		Timeout:    time.Duration(timeoutSec) * time.Second,
	})
	return &s7DriverInstance{client: client}, nil
}

func resolveTagAddr(tag pluginsdk.Tag) (s7Addr, error) {
	raw := ""
	strLen := 0
	if tag.Config != nil {
		if a, ok := tag.Config["address"].(string); ok && strings.TrimSpace(a) != "" {
			raw = strings.TrimSpace(a)
		}
		strLen = intFromConfig(tag.Config, "stringLength", 0)
	}
	if raw == "" {
		raw = strings.TrimSpace(tag.Address)
	}
	return parseS7Address(raw, tag.Type, strLen)
}

func (d *s7DriverInstance) ValidateTag(tag pluginsdk.Tag) error {
	_, err := resolveTagAddr(tag)
	return err
}

func (d *s7DriverInstance) ReadTags(ctx context.Context, tags []pluginsdk.Tag) ([]pluginsdk.TagValue, error) {
	now := time.Now()
	out := make([]pluginsdk.TagValue, len(tags))
	addrs := make([]s7Addr, 0, len(tags))
	indices := make([]int, 0, len(tags))

	var okCount, errCount int64
	var lastErr string

	for i, tag := range tags {
		addr, err := resolveTagAddr(tag)
		if err != nil {
			out[i] = pluginsdk.TagValue{
				TagID:   tag.ID,
				Name:    tag.Name,
				Quality: pluginsdk.QualityBad,
				Time:    now,
				Error:   err.Error(),
			}
			errCount++
			lastErr = err.Error()
			continue
		}
		addrs = append(addrs, addr)
		indices = append(indices, i)
	}

	if len(addrs) > 0 {
		results, _ := d.client.ReadItems(ctx, addrs)
		for k, res := range results {
			idx := indices[k]
			tag := tags[idx]
			if res.Err != nil {
				out[idx] = pluginsdk.TagValue{
					TagID:   tag.ID,
					Name:    tag.Name,
					Quality: pluginsdk.QualityBad,
					Time:    now,
					Error:   res.Err.Error(),
				}
				errCount++
				lastErr = res.Err.Error()
				continue
			}
			out[idx] = pluginsdk.TagValue{
				TagID:   tag.ID,
				Name:    tag.Name,
				Value:   res.Value,
				Quality: pluginsdk.QualityGood,
				Time:    now,
			}
			okCount++
		}
	}

	d.mu.Lock()
	d.okReads += okCount
	d.errReads += errCount
	d.lastTime = now
	d.lastError = lastErr
	d.mu.Unlock()
	return out, nil
}

func (d *s7DriverInstance) WriteTag(ctx context.Context, tag pluginsdk.Tag, value interface{}) error {
	if strings.EqualFold(string(tag.Access), string(pluginsdk.AccessRO)) {
		return fmt.Errorf("tag %q is read-only", tag.Name)
	}
	addr, err := resolveTagAddr(tag)
	if err != nil {
		return err
	}
	data, err := encodeS7Value(addr, value)
	if err != nil {
		return err
	}
	errs := d.client.WriteItems(ctx, []s7WriteItem{{Addr: addr, Data: data}})
	d.mu.Lock()
	d.lastTime = time.Now()
	if errs[0] != nil {
		d.errWrites++
		d.lastError = errs[0].Error()
		d.mu.Unlock()
		return errs[0]
	}
	d.okWrites++
	d.lastError = ""
	d.mu.Unlock()
	return nil
}

func (d *s7DriverInstance) WriteTags(ctx context.Context, writes []pluginsdk.TagWrite) []pluginsdk.TagWriteResult {
	results := make([]pluginsdk.TagWriteResult, len(writes))
	items := make([]s7WriteItem, 0, len(writes))
	indices := make([]int, 0, len(writes))

	for i, w := range writes {
		results[i].TagID = w.Tag.ID
		if strings.EqualFold(string(w.Tag.Access), string(pluginsdk.AccessRO)) {
			results[i].Error = fmt.Sprintf("tag %q is read-only", w.Tag.Name)
			continue
		}
		addr, err := resolveTagAddr(w.Tag)
		if err != nil {
			results[i].Error = err.Error()
			continue
		}
		data, err := encodeS7Value(addr, w.Value)
		if err != nil {
			results[i].Error = err.Error()
			continue
		}
		items = append(items, s7WriteItem{Addr: addr, Data: data})
		indices = append(indices, i)
	}

	if len(items) > 0 {
		errs := d.client.WriteItems(ctx, items)
		d.mu.Lock()
		d.lastTime = time.Now()
		for k, err := range errs {
			if err != nil {
				results[indices[k]].Error = err.Error()
				d.errWrites++
				d.lastError = err.Error()
			} else {
				d.okWrites++
			}
		}
		d.mu.Unlock()
	}
	return results
}

func (d *s7DriverInstance) Status() pluginsdk.DriverStatus {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return pluginsdk.DriverStatus{
		Connected: d.client.isConnected(),
		LastError: d.lastError,
		LastTime:  d.lastTime,
		Stats: map[string]int64{
			"ok.read":  d.okReads,
			"err":      d.errReads + d.errWrites,
			"ok.write": d.okWrites,
		},
	}
}

func (d *s7DriverInstance) Close() error {
	return d.client.Close()
}

func strFromConfig(cfg map[string]interface{}, key string) string {
	if cfg == nil {
		return ""
	}
	if s, ok := cfg[key].(string); ok {
		return s
	}
	return ""
}

func intFromConfig(cfg map[string]interface{}, key string, def int) int {
	if cfg == nil {
		return def
	}
	switch v := cfg[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	}
	return def
}

func main() {
	printManifest := flag.Bool("print-manifest", false, "Print plugin manifest JSON and exit")
	flag.Parse()

	if *printManifest {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(buildManifest()); err != nil {
			fmt.Fprintf(os.Stderr, "encode manifest: %v\n", err)
			os.Exit(1)
		}
		return
	}

	err := pluginsdk.ServeDriver(context.Background(), func(ctx context.Context, init pluginsdk.InstanceInit, _ pluginsdk.DriverHost) (pluginsdk.DriverInstance, error) {
		inst, err := newS7DriverInstance(init.Config)
		if err != nil {
			return nil, err
		}
		// Connect eagerly if possible; ignore transient failure so ReadTags can retry later.
		if cErr := inst.client.Connect(ctx); cErr != nil {
			inst.mu.Lock()
			inst.lastError = cErr.Error()
			inst.mu.Unlock()
		}
		return inst, nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "south-s7 exited: %v\n", err)
		os.Exit(1)
	}
}
