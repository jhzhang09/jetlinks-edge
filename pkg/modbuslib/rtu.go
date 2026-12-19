package modbuslib

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

// Author: jhzhang
// Date: 2026-12-19

// RTUConfig 是 Modbus RTU 串口参数。超时作用于单次请求的读截止时间。
type RTUConfig struct {
	Port     string
	Baud     int
	DataBits int
	Parity   string
	StopBits int
	Timeout  time.Duration
}

// serialReadWriter 是 RTU 客户端依赖的串口能力。测试用内存端口，现场用系统串口。
type serialReadWriter interface {
	io.ReadWriteCloser
	SetReadTimeout(time.Duration) error
}

// RTUClient 按 Modbus RTU 帧（地址、PDU、CRC16）访问串口从站。
type RTUClient struct {
	cfg     RTUConfig
	port    serialReadWriter
	owned   bool
	timeout time.Duration
	hook    TraceHook
}

// NewRTUClient 创建尚未打开串口的 RTU 客户端。
func NewRTUClient(cfg RTUConfig) *RTUClient {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &RTUClient{cfg: cfg, timeout: timeout}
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
	c.hook = hook
}

// Connected 报告串口是否已经打开。
func (c *RTUClient) Connected() bool {
	return c != nil && c.port != nil
}

// ConnectContext 打开串口。已经打开时直接复用。
func (c *RTUClient) ConnectContext(ctx context.Context) error {
	if c.port != nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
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
	if c == nil || c.port == nil {
		return nil
	}
	port := c.port
	owned := c.owned
	c.port = nil
	c.owned = false
	if !owned {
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

func (c *RTUClient) emit(direction string, frame []byte) {
	if c == nil || c.hook == nil || len(frame) == 0 {
		return
	}
	cp := make([]byte, len(frame))
	copy(cp, frame)
	c.hook(direction, cp)
}

func (c *RTUClient) request(ctx context.Context, slaveID byte, pdu []byte) ([]byte, error) {
	if c == nil || c.port == nil {
		return nil, errors.New("modbus rtu: port is not open")
	}
	if len(pdu) == 0 {
		return nil, errors.New("modbus rtu: empty pdu")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	frame := appendCRC(append([]byte{slaveID}, pdu...))
	c.emit("tx", frame)
	if _, err := c.port.Write(frame); err != nil {
		return nil, fmt.Errorf("modbus rtu write: %w", err)
	}
	timeout := c.timeout
	if deadline, ok := ctx.Deadline(); ok {
		if remain := time.Until(deadline); remain > 0 && remain < timeout {
			timeout = remain
		}
	}
	resp, err := readRTUFrame(c.port, timeout)
	if err != nil {
		return nil, err
	}
	c.emit("rx", resp)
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

func readRTUFrame(port serialReadWriter, timeout time.Duration) ([]byte, error) {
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
		}
		if frame, ok := completeRTUFrame(buf); ok {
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

func completeRTUFrame(buf []byte) ([]byte, bool) {
	if len(buf) < 4 {
		return nil, false
	}
	need := expectedRTULength(buf)
	if need < 4 || len(buf) < need {
		return nil, false
	}
	frame := buf[:need]
	crc := CRC16(frame[:need-2])
	got := binary.LittleEndian.Uint16(frame[need-2:])
	if crc != got {
		return nil, false
	}
	return append([]byte(nil), frame...), true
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
	resp, err := c.request(ctx, slaveID, pdu)
	if err != nil {
		return nil, err
	}
	return responseData(resp, (int(quantity)+7)/8)
}

func (c *RTUClient) ReadDiscreteInputsWithSlaveIDContext(ctx context.Context, slaveID byte, addr, quantity uint16) ([]byte, error) {
	if quantity < 1 || quantity > 2000 {
		return nil, errors.New("quantity out of range (1-2000)")
	}
	pdu := make([]byte, 5)
	pdu[0] = 0x02
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], quantity)
	resp, err := c.request(ctx, slaveID, pdu)
	if err != nil {
		return nil, err
	}
	return responseData(resp, (int(quantity)+7)/8)
}

func (c *RTUClient) ReadHoldingRegistersWithSlaveIDContext(ctx context.Context, slaveID byte, addr, quantity uint16) ([]byte, error) {
	if quantity < 1 || quantity > 125 {
		return nil, errors.New("quantity out of range (1-125)")
	}
	pdu := make([]byte, 5)
	pdu[0] = 0x03
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], quantity)
	resp, err := c.request(ctx, slaveID, pdu)
	if err != nil {
		return nil, err
	}
	return responseData(resp, int(quantity)*2)
}

func (c *RTUClient) ReadInputRegistersWithSlaveIDContext(ctx context.Context, slaveID byte, addr, quantity uint16) ([]byte, error) {
	if quantity < 1 || quantity > 125 {
		return nil, errors.New("quantity out of range (1-125)")
	}
	pdu := make([]byte, 5)
	pdu[0] = 0x04
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], quantity)
	resp, err := c.request(ctx, slaveID, pdu)
	if err != nil {
		return nil, err
	}
	return responseData(resp, int(quantity)*2)
}

func (c *RTUClient) WriteSingleCoilWithSlaveIDContext(ctx context.Context, slaveID byte, addr uint16, value uint16) error {
	pdu := make([]byte, 5)
	pdu[0] = 0x05
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], value)
	_, err := c.request(ctx, slaveID, pdu)
	return err
}

func (c *RTUClient) WriteSingleRegisterWithSlaveIDContext(ctx context.Context, slaveID byte, addr uint16, value uint16) error {
	pdu := make([]byte, 5)
	pdu[0] = 0x06
	binary.BigEndian.PutUint16(pdu[1:3], addr)
	binary.BigEndian.PutUint16(pdu[3:5], value)
	_, err := c.request(ctx, slaveID, pdu)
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
	_, err := c.request(ctx, slaveID, pdu)
	return err
}
