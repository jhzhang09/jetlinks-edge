package modbuslib

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCRC16KnownVector(t *testing.T) {
	// 01 03 00 00 00 0A 的标准 CRC 在线路上是 C5 CD。
	crc := CRC16([]byte{0x01, 0x03, 0x00, 0x00, 0x00, 0x0A})
	frame := appendCRC([]byte{0x01, 0x03, 0x00, 0x00, 0x00, 0x0A})
	if frame[len(frame)-2] != 0xC5 || frame[len(frame)-1] != 0xCD {
		t.Fatalf("crc wire bytes = %x, want C5 CD (uint16=%04x)", frame[len(frame)-2:], crc)
	}
}

type scriptPort struct {
	mu       sync.Mutex
	written  []byte
	resp     []byte
	off      int
	maxChunk int
	flushes  int
	queue    [][]byte
}

func (p *scriptPort) Read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.off >= len(p.resp) {
		return 0, errors.New("modbus rtu: read timeout")
	}
	remain := p.resp[p.off:]
	if p.maxChunk > 0 && len(remain) > p.maxChunk {
		remain = remain[:p.maxChunk]
	}
	n := copy(b, remain)
	p.off += n
	return n, nil
}

func (p *scriptPort) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.written = append(p.written, b...)
	if len(p.queue) > 0 {
		p.resp = p.queue[0]
		p.queue = p.queue[1:]
		p.off = 0
	}
	return len(b), nil
}

func (p *scriptPort) ResetInputBuffer() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flushes++
	return nil
}

func (p *scriptPort) Close() error                       { return nil }
func (p *scriptPort) SetReadTimeout(time.Duration) error { return nil }

func TestRTUReadHoldingAndException(t *testing.T) {
	// 从站 1，FC03，1 个寄存器，值 0x001A。
	payload := appendCRC([]byte{0x01, 0x03, 0x02, 0x00, 0x1A})
	port := &scriptPort{resp: payload}
	client := newRTUClientOn(port, time.Second)
	got, err := client.ReadHoldingRegistersWithSlaveIDContext(context.Background(), 1, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != 0x00 || got[1] != 0x1A {
		t.Fatalf("holding data = %x", got)
	}
	if len(port.written) < 8 || port.written[0] != 0x01 || port.written[1] != 0x03 {
		t.Fatalf("request = %x", port.written)
	}
	if port.flushes != 1 {
		t.Fatalf("flushes = %d, want 1", port.flushes)
	}

	ex := appendCRC([]byte{0x01, 0x83, 0x02})
	port.resp = ex
	port.off = 0
	port.written = nil
	_, err = client.ReadHoldingRegistersWithSlaveIDContext(context.Background(), 1, 0, 1)
	var exception *ExceptionError
	if !errors.As(err, &exception) || exception.FunctionCode != 0x03 || exception.ExceptionCode != 2 {
		t.Fatalf("exception = %v", err)
	}
	if !strings.Contains(err.Error(), "读保持寄存器") || !strings.Contains(err.Error(), "非法数据地址") {
		t.Fatalf("exception text = %v", err)
	}
	if port.flushes != 2 {
		t.Fatalf("flushes = %d, want 2", port.flushes)
	}
}

func TestRTUResyncNoiseCorruptAndEcho(t *testing.T) {
	valid := appendCRC([]byte{0x01, 0x03, 0x02, 0x12, 0x34})
	corrupt := append([]byte(nil), valid...)
	corrupt[len(corrupt)-1] ^= 0xFF
	echo := appendCRC([]byte{0x01, 0x03, 0x00, 0x00, 0x00, 0x01})

	stream := make([]byte, 0, 4+len(corrupt)+len(echo)+len(valid))
	stream = append(stream, 0xFF, 0x00, 0x02, 0x03) // leading noise / wrong slave
	stream = append(stream, corrupt...)             // corrupted CRC frame
	stream = append(stream, echo...)                // half-duplex echo of request
	stream = append(stream, valid...)               // actual response

	port := &scriptPort{resp: stream, maxChunk: 2}
	client := newRTUClientOn(port, time.Second)
	var rx []byte
	client.SetTraceHook(func(dir string, frame []byte) {
		if dir == "rx" {
			rx = append([]byte(nil), frame...)
		}
	})
	got, err := client.ReadHoldingRegistersWithSlaveIDContext(context.Background(), 1, 0, 1)
	if err != nil {
		t.Fatalf("read with noise/echo failed: %v", err)
	}
	if len(got) != 2 || got[0] != 0x12 || got[1] != 0x34 {
		t.Fatalf("got = %x, want 1234", got)
	}
	if len(rx) != len(valid) {
		t.Fatalf("rx trace len = %d, want %d", len(rx), len(valid))
	}
}

func TestRTUInterFrameDelayCalculationAndSpacing(t *testing.T) {
	if got := rtuInterFrameDelay(0, 0); got != 0 {
		t.Fatalf("baud=0 delay = %v, want 0", got)
	}
	if got := rtuInterFrameDelay(9600, 0); got < 4*time.Millisecond || got > 4100*time.Microsecond {
		t.Fatalf("baud=9600 delay = %v, want ~4.01ms", got)
	}
	if got := rtuInterFrameDelay(19200, 0); got < 2*time.Millisecond || got > 2100*time.Microsecond {
		t.Fatalf("baud=19200 delay = %v, want ~2.006ms", got)
	}
	if got := rtuInterFrameDelay(115200, 0); got != 1750*time.Microsecond {
		t.Fatalf("baud=115200 delay = %v, want 1.75ms", got)
	}
	if got := rtuInterFrameDelay(9600, 25*time.Millisecond); got != 25*time.Millisecond {
		t.Fatalf("override delay = %v, want 25ms", got)
	}

	valid := appendCRC([]byte{0x01, 0x03, 0x02, 0x00, 0x01})
	port := &scriptPort{queue: [][]byte{valid, valid}}
	client := NewRTUClient(RTUConfig{Baud: 9600, Timeout: time.Second, FrameDelay: 25 * time.Millisecond})
	client.port = port

	start := time.Now()
	if _, err := client.ReadHoldingRegistersWithSlaveIDContext(context.Background(), 1, 0, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ReadHoldingRegistersWithSlaveIDContext(context.Background(), 1, 0, 1); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 20*time.Millisecond {
		t.Fatalf("expected inter-frame delay >= 20ms, got %v", elapsed)
	}
}

func TestRTUClientConcurrentRequests(t *testing.T) {
	valid := appendCRC([]byte{0x01, 0x03, 0x02, 0x00, 0x2A})
	const workers = 8
	queue := make([][]byte, workers)
	for i := range queue {
		queue[i] = valid
	}
	port := &scriptPort{queue: queue}
	client := newRTUClientOn(port, time.Second)

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := client.ReadHoldingRegistersWithSlaveIDContext(context.Background(), 1, 0, 1)
			if err != nil {
				errs <- err
				return
			}
			if len(got) != 2 || got[1] != 0x2A {
				errs <- errors.New("unexpected register value")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent RTU read error: %v", err)
	}
	if port.flushes != workers {
		t.Fatalf("flushes = %d, want %d", port.flushes, workers)
	}
}

func TestRTUWriteMultipleCoils(t *testing.T) {
	// 从站 2，FC15，起始地址 0x0013，数量 10 (0x000A)
	resp := appendCRC([]byte{0x02, 0x0F, 0x00, 0x13, 0x00, 0x0A})
	port := &scriptPort{resp: resp}
	client := newRTUClientOn(port, time.Second)

	// 10 个线圈：bits = 1,0,1,1,0,0,1,1 (0xCD), 1,0 (0x01)
	vals := []bool{true, false, true, true, false, false, true, true, true, false}
	if err := client.WriteMultipleCoilsWithSlaveIDContext(context.Background(), 2, 0x0013, vals); err != nil {
		t.Fatalf("WriteMultipleCoils failed: %v", err)
	}
	wantPrefix := []byte{0x02, 0x0F, 0x00, 0x13, 0x00, 0x0A, 0x02, 0xCD, 0x01}
	wantFrame := appendCRC(wantPrefix)
	if len(port.written) != len(wantFrame) {
		t.Fatalf("written len = %d, want %d (%x)", len(port.written), len(wantFrame), port.written)
	}
	for i := range wantFrame {
		if port.written[i] != wantFrame[i] {
			t.Fatalf("frame[%d] = 0x%02x, want 0x%02x (full=%x)", i, port.written[i], wantFrame[i], port.written)
		}
	}

	if err := client.WriteMultipleCoilsWithSlaveIDContext(context.Background(), 2, 0, nil); err == nil {
		t.Fatal("expected error for empty coil slice")
	}
	tooMany := make([]bool, 1969)
	if err := client.WriteMultipleCoilsWithSlaveIDContext(context.Background(), 2, 0, tooMany); err == nil {
		t.Fatal("expected error for >1968 coils")
	}
}
