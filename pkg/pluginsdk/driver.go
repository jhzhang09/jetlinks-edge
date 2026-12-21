package pluginsdk

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
)

// DriverHost exposes controlled host calls available to southbound v2 plugins.
type DriverHost interface {
	PushValues(ctx context.Context, groupID string, values []TagValue) error
}

type driverHostAdapter struct {
	caller     *HostCaller
	instanceID string
}

func (h driverHostAdapter) PushValues(ctx context.Context, groupID string, values []TagValue) error {
	payload := map[string]interface{}{
		"groupId": groupID,
		"values":  values,
	}
	return h.caller.Call(ctx, h.instanceID, "pushValues", payload, nil)
}

// DriverInstance represents one multiplexed southbound connection instance.
type DriverInstance interface {
	ReadTags(ctx context.Context, tags []Tag) ([]TagValue, error)
	Status() DriverStatus
	Close() error
}

// TagWriter is an optional capability for single-tag writes.
type TagWriter interface {
	WriteTag(ctx context.Context, tag Tag, value interface{}) error
}

// BatchTagWriter is an optional capability for coalesced multi-tag writes.
type BatchTagWriter interface {
	WriteTags(ctx context.Context, writes []TagWrite) []TagWriteResult
}

// TagValidator is an optional capability for validating tag configs before saving.
type TagValidator interface {
	ValidateTag(tag Tag) error
}

// GroupSyncer is an optional capability for receiving group/tag topology updates (e.g. subscribe mode).
type GroupSyncer interface {
	SyncGroup(ctx context.Context, group Group, tags []Tag) error
	RemoveGroup(ctx context.Context, groupID string) error
}

// NodeBrowser is an optional capability for browsing device/address hierarchies.
type NodeBrowser interface {
	Browse(ctx context.Context, nodeID string) ([]NodeItem, error)
}

// FunctionInvoker is an optional capability for device function/service invocations.
type FunctionInvoker interface {
	InvokeFunction(ctx context.Context, functionID string, inputs interface{}) (interface{}, error)
}

// DriverFactory creates a new DriverInstance for initInstance.
type DriverFactory func(ctx context.Context, init InstanceInit, host DriverHost) (DriverInstance, error)

// ServeDriver runs a multiplexed v2 southbound plugin over os.Stdin and os.Stdout.
func ServeDriver(ctx context.Context, factory DriverFactory) error {
	return ServeDriverIO(ctx, os.Stdin, os.Stdout, factory)
}

// ServeDriverIO runs a multiplexed v2 southbound plugin over r and w.
func ServeDriverIO(ctx context.Context, r io.Reader, w io.Writer, factory DriverFactory) error {
	var (
		mu        sync.RWMutex
		instances = make(map[string]DriverInstance)
	)
	defer func() {
		mu.Lock()
		all := make([]DriverInstance, 0, len(instances))
		for id, inst := range instances {
			all = append(all, inst)
			delete(instances, id)
		}
		mu.Unlock()
		for _, inst := range all {
			_ = inst.Close()
		}
	}()

	get := func(instanceID string) (DriverInstance, error) {
		mu.RLock()
		inst, ok := instances[instanceID]
		mu.RUnlock()
		if !ok {
			return nil, fmt.Errorf("unknown driver instance %q", instanceID)
		}
		return inst, nil
	}

	return ServeIO(ctx, r, w, func(callCtx context.Context, instanceID, method string, payload json.RawMessage, host *HostCaller) (interface{}, error) {
		switch method {
		case "initInstance":
			var init InstanceInit
			if len(payload) > 0 {
				if err := json.Unmarshal(payload, &init); err != nil {
					return nil, fmt.Errorf("decode initInstance: %w", err)
				}
			}
			if init.InstanceID == "" {
				init.InstanceID = instanceID
			}
			adapter := driverHostAdapter{caller: host, instanceID: init.InstanceID}
			inst, err := factory(callCtx, init, adapter)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			prev := instances[init.InstanceID]
			instances[init.InstanceID] = inst
			mu.Unlock()
			if prev != nil {
				_ = prev.Close()
			}
			return map[string]interface{}{"ok": true}, nil

		case "closeInstance":
			mu.Lock()
			inst := instances[instanceID]
			delete(instances, instanceID)
			mu.Unlock()
			if inst != nil {
				if err := inst.Close(); err != nil {
					return nil, err
				}
			}
			return map[string]interface{}{"ok": true}, nil

		case "status":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			return inst.Status(), nil

		case "readTags":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			var req struct {
				Tags []Tag `json:"tags"`
			}
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("decode readTags: %w", err)
			}
			return inst.ReadTags(callCtx, req.Tags)

		case "writeTag":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			writer, ok := inst.(TagWriter)
			if !ok {
				return nil, fmt.Errorf("driver does not support writeTag")
			}
			var req struct {
				Tag   Tag         `json:"tag"`
				Value interface{} `json:"value"`
			}
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("decode writeTag: %w", err)
			}
			if err := writer.WriteTag(callCtx, req.Tag, req.Value); err != nil {
				return nil, err
			}
			return map[string]interface{}{"ok": true}, nil

		case "writeTags":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			var req struct {
				Writes []TagWrite `json:"writes"`
			}
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("decode writeTags: %w", err)
			}
			if batch, ok := inst.(BatchTagWriter); ok {
				return batch.WriteTags(callCtx, req.Writes), nil
			}
			writer, ok := inst.(TagWriter)
			if !ok {
				return nil, fmt.Errorf("driver does not support writeTags")
			}
			results := make([]TagWriteResult, len(req.Writes))
			for i, w := range req.Writes {
				results[i].TagID = w.Tag.ID
				if err := writer.WriteTag(callCtx, w.Tag, w.Value); err != nil {
					results[i].Error = err.Error()
				}
			}
			return results, nil

		case "validateTag":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			validator, ok := inst.(TagValidator)
			if !ok {
				return map[string]interface{}{"ok": true}, nil
			}
			var req struct {
				Tag Tag `json:"tag"`
			}
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("decode validateTag: %w", err)
			}
			if err := validator.ValidateTag(req.Tag); err != nil {
				return nil, err
			}
			return map[string]interface{}{"ok": true}, nil

		case "syncGroup":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			syncer, ok := inst.(GroupSyncer)
			if !ok {
				return map[string]interface{}{"ok": true}, nil
			}
			var req struct {
				Group Group `json:"group"`
				Tags  []Tag `json:"tags"`
			}
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("decode syncGroup: %w", err)
			}
			if err := syncer.SyncGroup(callCtx, req.Group, req.Tags); err != nil {
				return nil, err
			}
			return map[string]interface{}{"ok": true}, nil

		case "removeGroup":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			syncer, ok := inst.(GroupSyncer)
			if !ok {
				return map[string]interface{}{"ok": true}, nil
			}
			var req struct {
				GroupID string `json:"groupId"`
			}
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("decode removeGroup: %w", err)
			}
			if err := syncer.RemoveGroup(callCtx, req.GroupID); err != nil {
				return nil, err
			}
			return map[string]interface{}{"ok": true}, nil

		case "browse":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			browser, ok := inst.(NodeBrowser)
			if !ok {
				return nil, fmt.Errorf("driver does not support browse")
			}
			var req struct {
				NodeID string `json:"nodeId"`
			}
			if len(payload) > 0 {
				if err := json.Unmarshal(payload, &req); err != nil {
					return nil, fmt.Errorf("decode browse: %w", err)
				}
			}
			return browser.Browse(callCtx, req.NodeID)

		case "invokeFunction":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			invoker, ok := inst.(FunctionInvoker)
			if !ok {
				return nil, fmt.Errorf("driver does not support invokeFunction")
			}
			var req struct {
				FunctionID string      `json:"functionId"`
				Inputs     interface{} `json:"inputs"`
			}
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("decode invokeFunction: %w", err)
			}
			return invoker.InvokeFunction(callCtx, req.FunctionID, req.Inputs)

		default:
			return nil, fmt.Errorf("unsupported driver method: %s", method)
		}
	})
}
