package pluginsdk

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
)

// NorthHost exposes controlled host calls available to northbound v2 plugins.
type NorthHost interface {
	ExecuteCommand(ctx context.Context, cmd NorthCommand) (NorthCommandReply, error)
	GroupStatus(ctx context.Context, groupID string) (DriverStatus, bool, error)
}

type northHostAdapter struct {
	caller     *HostCaller
	instanceID string
}

func (h northHostAdapter) ExecuteCommand(ctx context.Context, cmd NorthCommand) (NorthCommandReply, error) {
	var reply NorthCommandReply
	if err := h.caller.Call(ctx, h.instanceID, "executeCommand", cmd, &reply); err != nil {
		return reply, err
	}
	return reply, nil
}

func (h northHostAdapter) GroupStatus(ctx context.Context, groupID string) (DriverStatus, bool, error) {
	var resp struct {
		Exists bool         `json:"exists"`
		Status DriverStatus `json:"status"`
	}
	err := h.caller.Call(ctx, h.instanceID, "groupStatus", map[string]string{"groupId": groupID}, &resp)
	return resp.Status, resp.Exists, err
}

// NorthInstance represents one multiplexed northbound application instance.
type NorthInstance interface {
	Send(ctx context.Context, msg NorthMessage) error
	State() NorthState
	Close() error
}

// BindingAware is an optional capability for northbound plugins tracking group bindings.
type BindingAware interface {
	RegisterBinding(ctx context.Context, group Group, binding GroupNorthAppBinding) error
	DeregisterBinding(ctx context.Context, group Group, binding GroupNorthAppBinding) error
}

// NorthFactory creates a new NorthInstance for initInstance.
type NorthFactory func(ctx context.Context, init InstanceInit, host NorthHost) (NorthInstance, error)

// ServeNorth runs a multiplexed v2 northbound plugin over os.Stdin and os.Stdout.
func ServeNorth(ctx context.Context, factory NorthFactory) error {
	return ServeNorthIO(ctx, os.Stdin, os.Stdout, factory)
}

// ServeNorthIO runs a multiplexed v2 northbound plugin over r and w.
func ServeNorthIO(ctx context.Context, r io.Reader, w io.Writer, factory NorthFactory) error {
	var (
		mu        sync.RWMutex
		instances = make(map[string]NorthInstance)
	)
	defer func() {
		mu.Lock()
		all := make([]NorthInstance, 0, len(instances))
		for id, inst := range instances {
			all = append(all, inst)
			delete(instances, id)
		}
		mu.Unlock()
		for _, inst := range all {
			_ = inst.Close()
		}
	}()

	get := func(instanceID string) (NorthInstance, error) {
		mu.RLock()
		inst, ok := instances[instanceID]
		mu.RUnlock()
		if !ok {
			return nil, fmt.Errorf("unknown north instance %q", instanceID)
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
			adapter := northHostAdapter{caller: host, instanceID: init.InstanceID}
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
			return inst.State(), nil

		case "send":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			var req struct {
				Message NorthMessage `json:"message"`
			}
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("decode send: %w", err)
			}
			if err := inst.Send(callCtx, req.Message); err != nil {
				return nil, err
			}
			return map[string]interface{}{"ok": true}, nil

		case "registerBinding":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			aware, ok := inst.(BindingAware)
			if !ok {
				return map[string]interface{}{"ok": true}, nil
			}
			var req struct {
				Group   Group                `json:"group"`
				Binding GroupNorthAppBinding `json:"binding"`
			}
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("decode registerBinding: %w", err)
			}
			if err := aware.RegisterBinding(callCtx, req.Group, req.Binding); err != nil {
				return nil, err
			}
			return map[string]interface{}{"ok": true}, nil

		case "deregisterBinding":
			inst, err := get(instanceID)
			if err != nil {
				return nil, err
			}
			aware, ok := inst.(BindingAware)
			if !ok {
				return map[string]interface{}{"ok": true}, nil
			}
			var req struct {
				Group   Group                `json:"group"`
				Binding GroupNorthAppBinding `json:"binding"`
			}
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("decode deregisterBinding: %w", err)
			}
			if err := aware.DeregisterBinding(callCtx, req.Group, req.Binding); err != nil {
				return nil, err
			}
			return map[string]interface{}{"ok": true}, nil

		default:
			return nil, fmt.Errorf("unsupported north method: %s", method)
		}
	})
}
