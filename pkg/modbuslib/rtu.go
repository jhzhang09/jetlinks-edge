package modbuslib

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Author: jhzhang
// Date: 2026-12-19

// RTUConfig 是 Modbus RTU 串口参数。超时作用于单次请求的读截止时间。
type RTUConfig struct {
	Port       string
	Baud       int
	DataBits   int
	Parity     string
	StopBits   int
	Timeout    time.Duration
	FrameDelay time.Duration
}

// serialReadWriter 是 RTU 客户端依赖的串口能力。测试用内存端口，现场用系统串口。
type serialReadWriter interface {
	io.ReadWriteCloser
	SetReadTimeout(time.Duration) error
}

// inputFlusher 是串口输入缓冲清理能力（go.bug.st/serial.Port 已实现）。
type inputFlusher interface {
	ResetInputBuffer() error
}

// RTUClient 按 Modbus RTU 帧（地址、PDU、CRC16）访问串口从站。
// 并发安全：通过互斥锁串行化同一串口上的请求。
type RTUClient struct {
	mu          sync.Mutex
	cfg         RTUConfig
	port        serialReadWriter
	owned       bool
	timeout     time.Duration
	frameDelay  time.Duration
	lastFrameAt time.Time
	hook        TraceHook
}

func rtuInterFrameDelay(baud int, override time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	if baud <= 0 {
		return 0
	}
	const minDelay = 1750 * time.Microsecond
	if baud > 19200 {
		return minDelay
	}
	// Modbus RTU t3.5 = 3.5 个字符时间 * 11 bit/字符 = 38.5 bit / baud。
	d := time.Duration((38500000+baud-1)/baud) * time.Microsecond
	if d < minDelay {
		return minDelay
	}
	return d
}

// NewRTUClient 创建尚未打开串口的 RTU 客户端。
func NewRTUClient(cfg RTUConfig) *RTUClient {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &RTUClient{
		cfg:        cfg,
		timeout:    timeout,
		frameDelay: rtuInterFrameDelay(cfg.Baud, cfg.FrameDelay),
	}
}

// newRTUClientOn 把已打开的端口交给客户端，供无硬件测试使用。
func newRTUClientOn(port serialReadWriter, timeout time.Duration) *RTUClient {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &RTUClient{port: port, timeout: timeout}
}

// SetTraceHook 设置原始 RTU 帧抓包回调。
func (c *RTUClient) SetTraceHook(hook TraceHook) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.hook = hook
	c.mu.Unlock()
}

// Connected 报告串口是否已经打开。
func (c *RTUClient) Connected() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.port != nil
}

// ConnectContext 打开串口。已经打开时直接复用。
func (c *RTUClient) ConnectContext(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.port != nil {
		return nil
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	port, err := openSerialPort(c.cfg)
	if err != nil {
		return err
	}
	c.port = port
	c.owned = true
	return nil
}

// Close 关闭由客户端自己打开的串口。
func (c *RTUClient) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	port := c.port
	owned := c.owned
	c.port = nil
	c.owned = false
	c.mu.Unlock()
	if port == nil || !owned {
		return nil
	}
	return port.Close()
}

// CRC16 计算 Modbus RTU CRC，多项式 0xA001，初值 0xFFFF。
func CRC16(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc ^= uint16(b)
		for i := 0; i < 8; i++ {
			if crc&1 != 0 {
				crc = (crc >> 1) ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

func appendCRC(frame []byte) []byte {
	crc := CRC16(frame)
	return append(frame, byte(crc), byte(crc>>8))
}

func (c *RTUClient) emitLocked(direction string, frame []byte) {
	if c == nil || c.hook == nil || len(frame) == 0 {
		return
	}
	cp := make([]byte, len(frame))
	copy(cp, frame)
	c.hook(direction, cp)
}

func (c *RTUClient) request(ctx context.Context, slaveID byte, pdu []byte, expectedDataBytes int) ([]byte, error) {
	if c == nil {
		return nil, errors.New("modbus rtu: port is not open")
	}
	if len(pdu) == 0 {
		return nil, errors.New("modbus rtu: empty pdu")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.port == nil {
		return nil, errors.New("modbus rtu: port is not open")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if c.frameDelay > 0 && !c.lastFrameAt.IsZero() {
		if wait := c.frameDelay - time.Since(c.lastFrameAt); wait > 0 {
			timer := time.NewTimer(wait)
			if ctx != nil {
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
			} else {
				<-timer.C
			}
			timer.Stop()
		}
	}
	if flusher, ok := c.port.(inputFlusher); ok {
		_ = flusher.ResetInputBuffer()
	}
	frame := appendCRC(append([]byte{slaveID}, pdu...))
	c.emitLocked("tx", frame)
	defer func() { c.lastFrameAt = time.Now() }()
	if _, err := c.port.Write(frame); err != nil {
		return nil, fmt.Errorf("modbus rtu write: %w", err)
	}
	timeout := c.timeout
	if ctx != nil {
		if deadline, ok := ctx.Deadline(); ok {
			if remain := time.Until(deadline); remain > 0 && remain < timeout {
				timeout = remain
			}
		}
	}
	resp, err := readRTUFrame(c.port, timeout, slaveID, pdu[0], expectedDataBytes)
	if err != nil {
		return nil, err
	}
	c.emitLocked("rx", resp)
	if resp[0] != slaveID {
		return nil, errors.New("modbus rtu: unit id mismatch")
	}
	body := resp[1 : len(resp)-2]
	if body[0]&0x80 != 0 {
		ec := byte(0)
		if len(body) > 1 {
			ec = body[1]
		}
		return nil, &ExceptionError{FunctionCode: body[0] &^ 0x80, ExceptionCode: ec}
	}
	if body[0] != pdu[0] {
		return nil, errors.New("modbus rtu: function code mismatch")
	}
	return body[1:], nil
}

const (
	maxRTUBufBytes  = 1024
	keepRTUBufBytes = 512
)

func readRTUFrame(port serialReadWriter, timeout time.Duration, slaveID, reqFC byte, expectedDataBytes int) ([]byte, error) {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 0, 8)
	tmp := make([]byte, 256)
	for {
		remain := time.Until(deadline)
		if remain <= 0 {
			return nil, errors.New("modbus rtu: read timeout")
		}
		if err := port.SetReadTimeout(remain); err != nil {
			return nil, err
		}
		n, err := port.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			if len(buf) > maxRTUBufBytes {
				buf = append(buf[:0], buf[len(buf)-keepRTUBufBytes:]...)
			}
		}
		if frame, ok := extractRTUFrame(buf, slaveID, reqFC, expectedDataBytes); ok {
			return frame, nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) == 0 {
				return nil, errors.New("modbus rtu: read timeout")
			}
			return nil, fmt.Errorf("modbus rtu read: %w", err)
		}
		if n == 0 {
			return nil, errors.New("modbus rtu: read timeout")
		}
	}
}

func extractRTUFrame(buf []byte, slaveID, reqFC byte, expectedDataBytes int) ([]byte, bool) {
	for i := 0; i <= len(buf)-4; i++ {
		if buf[i] != slaveID {
			continue
		}
		fc := buf[i+1]
		if fc != reqFC && fc != reqFC|0x80 {
			continue
		}
		need := expectedRTULength(buf[i:])
		if need < 4 || i+need > len(buf) {
			continue
		}
		if expectedDataBytes >= 0 && (fc == 0x01 || fc == 0x02 || fc == 0x03 || fc == 0x04) {
			if int(buf[i+2]) != expectedDataBytes {
				continue
			}
		}
		frame := buf[i : i+need]
		crc := CRC16(frame[:need-2])
		got := binary.LittleEndian.Uint16(frame[need-2:])
		if crc != got {
			continue
		}
		return append([]byte(nil), frame...), true
	}
	return nil, false
}

func expectedRTULength(buf []byte) int {
	if len(buf) < 2 {
		return 0
	}
	fc := buf[1]
	if fc&0x80 != 0 {
		return 5
	}
	switch fc {
	case 0x01, 0x02, 0x03, 0x04:
		if len(buf) < 3 {
			return 0
		}
		return 3 + int(buf[2]) + 2
	case 0x05, 0x06, 0x0F, 0x10:
		return 8
	default:
		return 0
	}
}

func (c *RTUClient) ReadCoilsWithSlaveIDContext(ctx context.Context, slaveID byte, addr, quantity uint16) ([]byte, error) {
	if quantity < 1 || quantity > 2000 {
		return nil, errors.New("quantity out of range (1-2000)")
	}
	pdu := make([]byte, 5)
	pdu[0] = 0x01
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], quantity)
	want := (int(quantity) + 7) / 8
	resp, err := c.request(ctx, slaveID, pdu, want)
	if err != nil {
		return nil, err
	}
	return responseData(resp, want)
}

func (c *RTUClient) ReadDiscreteInputsWithSlaveIDContext(ctx context.Context, slaveID byte, addr, quantity uint16) ([]byte, error) {
	if quantity < 1 || quantity > 2000 {
		return nil, errors.New("quantity out of range (1-2000)")
	}
	pdu := make([]byte, 5)
	pdu[0] = 0x02
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], quantity)
	want := (int(quantity) + 7) / 8
	resp, err := c.request(ctx, slaveID, pdu, want)
	if err != nil {
		return nil, err
	}
	return responseData(resp, want)
}

func (c *RTUClient) ReadHoldingRegistersWithSlaveIDContext(ctx context.Context, slaveID byte, addr, quantity uint16) ([]byte, error) {
	if quantity < 1 || quantity > 125 {
		return nil, errors.New("quantity out of range (1-125)")
	}
	pdu := make([]byte, 5)
	pdu[0] = 0x03
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], quantity)
	want := int(quantity) * 2
	resp, err := c.request(ctx, slaveID, pdu, want)
	if err != nil {
		return nil, err
	}
	return responseData(resp, want)
}

func (c *RTUClient) ReadInputRegistersWithSlaveIDContext(ctx context.Context, slaveID byte, addr, quantity uint16) ([]byte, error) {
	if quantity < 1 || quantity > 125 {
		return nil, errors.New("quantity out of range (1-125)")
	}
	pdu := make([]byte, 5)
	pdu[0] = 0x04
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], quantity)
	want := int(quantity) * 2
	resp, err := c.request(ctx, slaveID, pdu, want)
	if err != nil {
		return nil, err
	}
	return responseData(resp, want)
}

func (c *RTUClient) WriteSingleCoilWithSlaveIDContext(ctx context.Context, slaveID byte, addr uint16, value uint16) error {
	pdu := make([]byte, 5)
	pdu[0] = 0x05
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], value)
	_, err := c.request(ctx, slaveID, pdu, -1)
	return err
}

func (c *RTUClient) WriteSingleRegisterWithSlaveIDContext(ctx context.Context, slaveID byte, addr uint16, value uint16) error {
	pdu := make([]byte, 5)
	pdu[0] = 0x06
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], value)
	_, err := c.request(ctx, slaveID, pdu, -1)
	return err
}

func (c *RTUClient) WriteMultipleCoilsWithSlaveIDContext(ctx context.Context, slaveID byte, addr uint16, values []bool) error {
	n := uint16(len(values))
	if n < 1 || n > 1968 {
		return errors.New("quantity out of range (1-1968)")
	}
	byteCount := (int(n) + 7) / 8
	pdu := make([]byte, 6+byteCount)
	pdu[0] = 0x0F
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], n)
	pdu[5] = byte(byteCount)
	for i, v := range values {
		if v {
			pdu[6+i/8] |= 1 << (uint(i) % 8)
		}
	}
	_, err := c.request(ctx, slaveID, pdu, -1)
	return err
}

func (c *RTUClient) WriteMultipleRegistersWithSlaveIDContext(ctx context.Context, slaveID byte, addr uint16, values []uint16) error {
	n := uint16(len(values))
	if n < 1 || n > 123 {
		return errors.New("quantity out of range (1-123)")
	}
	pdu := make([]byte, 6+int(n)*2)
	pdu[0] = 0x10
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], n)
	pdu[5] = byte(n * 2)
	for i, v := range values {
		binary.BigEndian.PutUint16(pdu[6+i*2:8+i*2], v)
	}
	_, err := c.request(ctx, slaveID, pdu, -1)
	return err
}
