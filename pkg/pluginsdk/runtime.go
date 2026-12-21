package pluginsdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
)

const (
	scannerInitBuf = 64 * 1024
	scannerMaxBuf  = 4 * 1024 * 1024
)

type wireFrame struct {
	ID         uint64          `json:"id"`
	InstanceID string          `json:"instanceId,omitempty"`
	HostCall   bool            `json:"hostCall,omitempty"`
	Method     string          `json:"method,omitempty"`
	Payload    json.RawMessage `json:"payload,omitempty"`
	Result     interface{}     `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
}

type hostReply struct {
	Result json.RawMessage
	Error  string
}

// HostCaller allows plugin instances to invoke controlled host calls back to JetLinks Edge.
type HostCaller struct {
	writeMu sync.Mutex
	enc     *json.Encoder

	mu      sync.Mutex
	pending map[uint64]chan hostReply
	nextID  atomic.Uint64
	done    chan struct{}
}

func newHostCaller(w io.Writer) *HostCaller {
	return &HostCaller{
		enc:     json.NewEncoder(w),
		pending: make(map[uint64]chan hostReply),
		done:    make(chan struct{}),
	}
}

func (c *HostCaller) writeFrame(frame wireFrame) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.enc.Encode(frame)
}

// Call invokes a host-side RPC method for instanceID and decodes the result into out if non-nil.
func (c *HostCaller) Call(ctx context.Context, instanceID, method string, payload, out interface{}) error {
	var rawPayload json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode host call payload %s: %w", method, err)
		}
		rawPayload = b
	}

	id := c.nextID.Add(1)
	ch := make(chan hostReply, 1)

	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return errors.New("plugin host connection closed")
	default:
	}
	c.pending[id] = ch
	c.mu.Unlock()

	err := c.writeFrame(wireFrame{
		ID:         id,
		InstanceID: instanceID,
		HostCall:   true,
		Method:     method,
		Payload:    rawPayload,
	})
	if err != nil {
		c.removePending(id)
		return fmt.Errorf("send host call %s: %w", method, err)
	}

	select {
	case <-ctx.Done():
		c.removePending(id)
		return ctx.Err()
	case <-c.done:
		select {
		case reply := <-ch:
			return decodeHostReply(method, reply, out)
		default:
			c.removePending(id)
			return errors.New("plugin host connection closed")
		}
	case reply := <-ch:
		return decodeHostReply(method, reply, out)
	}
}

func (c *HostCaller) dispatchReply(id uint64, raw json.RawMessage, errMsg string) {
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch != nil {
		ch <- hostReply{Result: raw, Error: errMsg}
	}
}

func (c *HostCaller) removePending(id uint64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *HostCaller) close() {
	c.mu.Lock()
	select {
	case <-c.done:
	default:
		close(c.done)
	}
	c.mu.Unlock()
}

func decodeHostReply(method string, reply hostReply, out interface{}) error {
	if reply.Error != "" {
		return errors.New(reply.Error)
	}
	if out == nil || len(reply.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(reply.Result, out); err != nil {
		return fmt.Errorf("decode host call response %s: %w", method, err)
	}
	return nil
}

// RequestHandler processes a single multiplexed RPC request from the host.
type RequestHandler func(ctx context.Context, instanceID, method string, payload json.RawMessage, host *HostCaller) (interface{}, error)

// Serve runs the NDJSON RPC loop over os.Stdin and os.Stdout until EOF or ctx cancellation.
func Serve(ctx context.Context, handler RequestHandler) error {
	return ServeIO(ctx, os.Stdin, os.Stdout, handler)
}

// ServeIO runs the multiplexed v2 NDJSON RPC loop over r and w.
func ServeIO(ctx context.Context, r io.Reader, w io.Writer, handler RequestHandler) error {
	if handler == nil {
		return errors.New("plugin request handler is required")
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	host := newHostCaller(w)
	defer host.close()

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, scannerInitBuf), scannerMaxBuf)

	var wg sync.WaitGroup
	var scanErr error

	lineCh := make(chan []byte, 32)
	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		defer close(lineCh)
		for scanner.Scan() {
			buf := make([]byte, len(scanner.Bytes()))
			copy(buf, scanner.Bytes())
			select {
			case lineCh <- buf:
			case <-runCtx.Done():
				return
			}
		}
		scanErr = scanner.Err()
	}()

	for {
		select {
		case <-runCtx.Done():
			host.close()
			wg.Wait()
			return runCtx.Err()
		case rawLine, ok := <-lineCh:
			if !ok {
				host.close()
				wg.Wait()
				return scanErr
			}
			var rawMsg struct {
				ID         uint64          `json:"id"`
				InstanceID string          `json:"instanceId,omitempty"`
				HostCall   bool            `json:"hostCall,omitempty"`
				Method     string          `json:"method,omitempty"`
				Payload    json.RawMessage `json:"payload,omitempty"`
				Result     json.RawMessage `json:"result,omitempty"`
				Error      string          `json:"error,omitempty"`
			}
			if err := json.Unmarshal(rawLine, &rawMsg); err != nil {
				Logf("invalid rpc frame: %v", err)
				continue
			}
			if rawMsg.HostCall {
				host.dispatchReply(rawMsg.ID, rawMsg.Result, rawMsg.Error)
				continue
			}
			wg.Add(1)
			go func(id uint64, instanceID, method string, payload json.RawMessage) {
				defer wg.Done()
				res, err := handler(runCtx, instanceID, method, payload, host)
				resp := wireFrame{
					ID:         id,
					InstanceID: instanceID,
				}
				if err != nil {
					resp.Error = err.Error()
				} else if res != nil {
					resp.Result = res
				}
				if wErr := host.writeFrame(resp); wErr != nil {
					Logf("write rpc response for %s failed: %v", method, wErr)
					cancel()
				}
			}(rawMsg.ID, rawMsg.InstanceID, rawMsg.Method, rawMsg.Payload)
		}
	}
}

// Logf writes a structured diagnostic message to stderr so stdout remains clean for NDJSON RPC.
func Logf(format string, args ...interface{}) {
	_, _ = fmt.Fprintf(os.Stderr, format+"\n", args...)
}
