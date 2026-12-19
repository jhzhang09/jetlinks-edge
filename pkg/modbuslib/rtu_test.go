package modbuslib

import (
	"context"
	"errors"
	"strings"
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
	written []byte
	resp    []byte
	off     int
}

func (p *scriptPort) Read(b []byte) (int, error) {
	if p.off >= len(p.resp) {
		return 0, errors.New("modbus rtu: read timeout")
	}
	n := copy(b, p.resp[p.off:])
	p.off += n
	return n, nil
}

func (p *scriptPort) Write(b []byte) (int, error) {
	p.written = append(p.written, b...)
	return len(b), nil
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
}
