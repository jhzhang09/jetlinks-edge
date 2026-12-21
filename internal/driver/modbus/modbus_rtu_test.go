package modbus

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/pkg/modbuslib"
)

type fakeRTUClient struct {
	connected  bool
	connectErr error
	readErr    error
	regs       map[uint16]uint16
	hook       modbuslib.TraceHook
	lastWrite  uint16
	closed     bool
}

func (f *fakeRTUClient) SetTraceHook(hook modbuslib.TraceHook) { f.hook = hook }
func (f *fakeRTUClient) Close() error {
	f.connected = false
	f.closed = true
	return nil
}
func (f *fakeRTUClient) Connected() bool { return f.connected }
func (f *fakeRTUClient) ConnectContext(ctx context.Context) error {
	if f.connectErr != nil {
		return f.connectErr
	}
	f.connected = true
	return nil
}
func (f *fakeRTUClient) ReadCoilsWithSlaveIDContext(context.Context, byte, uint16, uint16) ([]byte, error) {
	return nil, errors.New("unsupported")
}
func (f *fakeRTUClient) ReadDiscreteInputsWithSlaveIDContext(context.Context, byte, uint16, uint16) ([]byte, error) {
	return nil, errors.New("unsupported")
}
func (f *fakeRTUClient) ReadInputRegistersWithSlaveIDContext(context.Context, byte, uint16, uint16) ([]byte, error) {
	return nil, errors.New("unsupported")
}
func (f *fakeRTUClient) ReadHoldingRegistersWithSlaveIDContext(_ context.Context, _ byte, addr, quantity uint16) ([]byte, error) {
	if f.hook != nil {
		f.hook("tx", []byte{0x01, 0x03})
	}
	if f.readErr != nil {
		return nil, f.readErr
	}
	out := make([]byte, int(quantity)*2)
	for i := uint16(0); i < quantity; i++ {
		binary.BigEndian.PutUint16(out[i*2:i*2+2], f.regs[addr+i])
	}
	if f.hook != nil {
		f.hook("rx", out)
	}
	return out, nil
}
func (f *fakeRTUClient) WriteSingleCoilWithSlaveIDContext(context.Context, byte, uint16, uint16) error {
	return nil
}
func (f *fakeRTUClient) WriteSingleRegisterWithSlaveIDContext(_ context.Context, _ byte, _ uint16, value uint16) error {
	f.lastWrite = value
	return nil
}
func (f *fakeRTUClient) WriteMultipleRegistersWithSlaveIDContext(context.Context, byte, uint16, []uint16) error {
	return nil
}

func TestParseRTUConfigValidation(t *testing.T) {
	cfg, err := parseRTUConfig(map[string]interface{}{
		"serialPort": " /dev/ttyUSB0 ",
	})
	if err != nil {
		t.Fatalf("default config error: %v", err)
	}
	if cfg.SerialPort != "/dev/ttyUSB0" || cfg.Baud != 9600 || cfg.DataBits != 8 || cfg.Parity != "none" || cfg.StopBits != 1 || cfg.UnitID != 1 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	cfg, err = parseRTUConfig(map[string]interface{}{
		"serialPort": "/dev/ttyS1",
		"baud":       19200,
		"dataBits":   "7",
		"parity":     "even",
		"stopBits":   "2",
		"timeout":    "1500ms",
		"frameDelay": "10ms",
		"unitId":     3,
	})
	if err != nil {
		t.Fatalf("custom config error: %v", err)
	}
	if cfg.Baud != 19200 || cfg.DataBits != 7 || cfg.Parity != "even" || cfg.StopBits != 2 ||
		cfg.Timeout != 1500*time.Millisecond || cfg.FrameDelay != 10*time.Millisecond || cfg.UnitID != 3 {
		t.Fatalf("unexpected custom config: %+v", cfg)
	}

	cases := []struct {
		name string
		in   map[string]interface{}
	}{
		{"nil", nil},
		{"missing port", map[string]interface{}{"baud": 9600}},
		{"bad baud", map[string]interface{}{"serialPort": "/dev/ttyUSB0", "baud": 0}},
		{"bad dataBits", map[string]interface{}{"serialPort": "/dev/ttyUSB0", "dataBits": 6}},
		{"bad parity", map[string]interface{}{"serialPort": "/dev/ttyUSB0", "parity": "mark"}},
		{"bad stopBits", map[string]interface{}{"serialPort": "/dev/ttyUSB0", "stopBits": 3}},
		{"bad frameDelay", map[string]interface{}{"serialPort": "/dev/ttyUSB0", "frameDelay": "not-a-duration"}},
		{"negative frameDelay", map[string]interface{}{"serialPort": "/dev/ttyUSB0", "frameDelay": "-1ms"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseRTUConfig(tc.in); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestRTUDriverLifecycleReadWriteAndException(t *testing.T) {
	drv, err := NewRTUDriver(context.Background(), "rtu-1", core.DriverConfig{
		Config: map[string]interface{}{
			"serialPort": "/dev/ttyUSB0",
			"baud":       9600,
			"frameDelay": "5ms",
		},
	})
	if err != nil {
		t.Fatalf("NewRTUDriver error: %v", err)
	}
	impl := drv.(*driverImpl)
	fake := &fakeRTUClient{regs: map[uint16]uint16{0: 42}}
	impl.openClient = func(ModbusConfig) (busClient, error) { return fake, nil }

	var dirs []string
	impl.SetTraceHook(func(dir string, _ []byte, _ string) {
		dirs = append(dirs, dir)
	})

	fake.connectErr = errors.New("permission denied")
	if err := impl.Connect(context.Background()); err == nil || !strings.Contains(err.Error(), "modbus rtu connect") {
		t.Fatalf("connect error = %v, want modbus rtu connect prefix", err)
	}
	impl.mu.Lock()
	impl.nextConnect = time.Time{}
	impl.mu.Unlock()
	fake.connectErr = nil

	if err := impl.Connect(context.Background()); err != nil {
		t.Fatalf("connect failed: %v", err)
	}
	if !impl.Status().Connected {
		t.Fatalf("expected connected status")
	}

	tag := core.Tag{
		ID:      "t1",
		Name:    "temp",
		Address: "40001",
		Type:    core.TypeUInt16,
		Access:  core.AccessRW,
		Config:  map[string]interface{}{"address": "40001", "byteOrder": "AB"},
	}
	vals, err := impl.ReadTags(context.Background(), []core.Tag{tag})
	if err != nil {
		t.Fatalf("ReadTags failed: %v", err)
	}
	if len(vals) != 1 || vals[0].Quality != core.QualityGood || vals[0].Value != uint16(42) {
		t.Fatalf("unexpected tag values: %+v", vals)
	}
	if len(dirs) != 2 || dirs[0] != "tx" || dirs[1] != "rx" {
		t.Fatalf("trace dirs = %v, want [tx rx]", dirs)
	}

	if err := impl.WriteTag(context.Background(), tag, 77); err != nil {
		t.Fatalf("WriteTag failed: %v", err)
	}
	if fake.lastWrite != 77 {
		t.Fatalf("lastWrite = %d, want 77", fake.lastWrite)
	}

	fake.readErr = &modbuslib.ExceptionError{FunctionCode: 0x03, ExceptionCode: 2}
	vals, err = impl.ReadTags(context.Background(), []core.Tag{tag})
	if err != nil {
		t.Fatalf("ReadTags with exception failed: %v", err)
	}
	if vals[0].Quality != core.QualityBad || !strings.Contains(vals[0].Error, "非法数据地址") {
		t.Fatalf("expected bad quality with Modbus exception, got %+v", vals[0])
	}
	if !impl.Status().Connected {
		t.Fatalf("Modbus exception should keep RTU connection healthy")
	}

	if err := impl.Disconnect(); err != nil {
		t.Fatalf("Disconnect failed: %v", err)
	}
	if !fake.closed || impl.Status().Connected {
		t.Fatalf("expected closed client after Disconnect")
	}
}
