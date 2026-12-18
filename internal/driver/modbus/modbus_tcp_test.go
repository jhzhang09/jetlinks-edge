package modbus

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func TestTypeMetaReturnsByteWidth(t *testing.T) {
	tests := []struct {
		typ  core.DataType
		want int
	}{
		{core.TypeInt16, 2},
		{core.TypeUInt32, 4},
		{core.TypeFloat64, 8},
	}
	for _, test := range tests {
		t.Run(string(test.typ), func(t *testing.T) {
			size, _, _, err := typeMeta(test.typ)
			if err != nil {
				t.Fatal(err)
			}
			if size != test.want {
				t.Fatalf("typeMeta(%s) size = %d, want %d", test.typ, size, test.want)
			}
		})
	}
}

func TestStatusReportsLastActivity(t *testing.T) {
	driver := &driverImpl{stats: map[string]int64{}}
	if status := driver.Status(); !status.LastTime.IsZero() {
		t.Fatalf("new driver LastTime = %s, want zero", status.LastTime)
	}

	driver.incErr(errors.New("read failed"))
	status := driver.Status()
	if status.LastError != "read failed" || status.LastTime.IsZero() {
		t.Fatalf("unexpected error status: %+v", status)
	}
	errorTime := status.LastTime

	time.Sleep(time.Millisecond)
	driver.incOK(3)
	status = driver.Status()
	if status.LastError != "" || !status.LastTime.After(errorTime) {
		t.Fatalf("unexpected success status: %+v", status)
	}
}

type mockModbusPLC struct {
	mu       sync.Mutex
	regs     map[uint32]uint16
	coils    map[uint32]bool
	failAddr map[uint32]byte
}

func newMockModbusPLC() *mockModbusPLC {
	return &mockModbusPLC{
		regs:     map[uint32]uint16{},
		coils:    map[uint32]bool{},
		failAddr: map[uint32]byte{},
	}
}

func keyU32(unit byte, addr uint16) uint32 {
	return uint32(unit)<<16 | uint32(addr)
}

func (m *mockModbusPLC) start(t *testing.T) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go m.serveConn(conn)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return host, port
}

func (m *mockModbusPLC) serveConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	for {
		hdr := make([]byte, 7)
		if _, err := io.ReadFull(conn, hdr); err != nil {
			return
		}
		plen := binary.BigEndian.Uint16(hdr[4:6])
		if plen < 2 {
			return
		}
		pdu := make([]byte, plen-1)
		if _, err := io.ReadFull(conn, pdu); err != nil {
			return
		}
		uid := hdr[6]
		respPDU := m.handlePDU(uid, pdu)
		out := make([]byte, 7+len(respPDU))
		copy(out[0:2], hdr[0:2])
		binary.BigEndian.PutUint16(out[4:6], uint16(len(respPDU)+1))
		out[6] = uid
		copy(out[7:], respPDU)
		if _, err := conn.Write(out); err != nil {
			return
		}
	}
}

func (m *mockModbusPLC) handlePDU(uid byte, pdu []byte) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	fc := pdu[0]
	switch fc {
	case 0x01:
		start := binary.BigEndian.Uint16(pdu[1:3])
		qty := binary.BigEndian.Uint16(pdu[3:5])
		nBytes := (int(qty) + 7) / 8
		resp := make([]byte, 2+nBytes)
		resp[0] = 0x01
		resp[1] = byte(nBytes)
		for i := uint16(0); i < qty; i++ {
			if m.coils[keyU32(uid, start+i)] {
				resp[2+i/8] |= 1 << (i % 8)
			}
		}
		return resp
	case 0x03:
		start := binary.BigEndian.Uint16(pdu[1:3])
		qty := binary.BigEndian.Uint16(pdu[3:5])
		for i := uint16(0); i < qty; i++ {
			if code, bad := m.failAddr[keyU32(uid, start+i)]; bad {
				return []byte{fc | 0x80, code}
			}
		}
		resp := make([]byte, 2+int(qty)*2)
		resp[0] = 0x03
		resp[1] = byte(qty * 2)
		for i := uint16(0); i < qty; i++ {
			binary.BigEndian.PutUint16(resp[2+int(i)*2:], m.regs[keyU32(uid, start+i)])
		}
		return resp
	case 0x06:
		addr := binary.BigEndian.Uint16(pdu[1:3])
		val := binary.BigEndian.Uint16(pdu[3:5])
		m.regs[keyU32(uid, addr)] = val
		out := make([]byte, len(pdu))
		copy(out, pdu)
		return out
	case 0x10:
		start := binary.BigEndian.Uint16(pdu[1:3])
		qty := binary.BigEndian.Uint16(pdu[3:5])
		for i := uint16(0); i < qty; i++ {
			m.regs[keyU32(uid, start+i)] = binary.BigEndian.Uint16(pdu[6+int(i)*2:])
		}
		return pdu[:5]
	default:
		return []byte{fc | 0x80, 0x01}
	}
}

func TestReadTagsMultiUnitIDAndBoolBitExtraction(t *testing.T) {
	plc := newMockModbusPLC()
	plc.regs[keyU32(1, 0)] = 0x0402 // bit 1 and bit 10 set
	plc.regs[keyU32(1, 1)] = 0x0000
	plc.regs[keyU32(1, 2)] = 0x0005
	plc.regs[keyU32(2, 0)] = 99
	plc.coils[keyU32(1, 0)] = false
	plc.coils[keyU32(1, 1)] = true

	host, port := plc.start(t)
	drv, err := NewDriver(context.Background(), "m1", core.DriverConfig{
		Config: map[string]interface{}{"host": host, "port": port, "unitId": 1},
	})
	if err != nil {
		t.Fatalf("NewDriver: %v", err)
	}
	defer func() { _ = drv.Disconnect() }()

	tags := []core.Tag{
		{ID: "u1-b1", Name: "b1", Address: "40001", Type: core.TypeBool, Config: map[string]interface{}{"bit": 1}},
		{ID: "u1-b2", Name: "b2", Address: "40001", Type: core.TypeBool, Config: map[string]interface{}{"bit": 2}},
		{ID: "u1-b10", Name: "b10", Address: "40001", Type: core.TypeBool, Bit: 10},
		{ID: "u1-nz0", Name: "nz0", Address: "40002", Type: core.TypeBool},
		{ID: "u1-nz1", Name: "nz1", Address: "40003", Type: core.TypeBool},
		{ID: "u2-reg", Name: "u2r", Address: "40001", Type: core.TypeInt16, Config: map[string]interface{}{"unitId": 2}},
		// Set Bit=1 on coil tag too to ensure ReadTags never shifts coil bit offset by t.Bit
		{ID: "c1", Name: "c1", Address: "00001", Type: core.TypeBool},
		{ID: "c2", Name: "c2", Address: "00002", Type: core.TypeBool, Bit: 1},
	}

	vals, err := drv.ReadTags(context.Background(), tags)
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	want := []interface{}{true, false, true, false, true, int16(99), false, true}
	for i, w := range want {
		if vals[i].Quality != core.QualityGood || vals[i].Value != w {
			t.Fatalf("tag[%d] (%s) = (%#v, %s, %q), want (%#v, good)", i, tags[i].ID, vals[i].Value, vals[i].Quality, vals[i].Error, w)
		}
	}
}

func TestWriteTagStringBoolBitAndInvertDecimal(t *testing.T) {
	plc := newMockModbusPLC()
	plc.regs[keyU32(1, 0)] = 0x0402 // bit 1 and bit 10 set
	host, port := plc.start(t)

	drv, err := NewDriver(context.Background(), "m2", core.DriverConfig{
		Config: map[string]interface{}{"host": host, "port": port, "unitId": 1},
	})
	if err != nil {
		t.Fatalf("NewDriver: %v", err)
	}
	defer func() { _ = drv.Disconnect() }()

	// AccessRO rejected
	if err := drv.WriteTag(context.Background(), core.Tag{ID: "ro", Address: "40001", Type: core.TypeInt16, Access: core.AccessRO}, 1); !errors.Is(err, core.ErrTagReadOnly) {
		t.Fatalf("expected ErrTagReadOnly, got %v", err)
	}

	// Register bit RMW write preserves existing bits
	bitTag := core.Tag{ID: "bit2", Name: "bit2", Address: "40001", Type: core.TypeBool, Access: core.AccessRW, Config: map[string]interface{}{"bit": 2}}
	if err := drv.WriteTag(context.Background(), bitTag, true); err != nil {
		t.Fatalf("WriteTag bit RMW: %v", err)
	}
	if plc.regs[keyU32(1, 0)] != 0x0406 {
		t.Fatalf("reg[0] after RMW = 0x%04x, want 0x0406", plc.regs[keyU32(1, 0)])
	}

	// Register plain bool write
	boolTag := core.Tag{ID: "bool", Name: "bool", Address: "40002", Type: core.TypeBool, Access: core.AccessRW}
	if err := drv.WriteTag(context.Background(), boolTag, "true"); err != nil {
		t.Fatalf("WriteTag bool: %v", err)
	}
	if plc.regs[keyU32(1, 1)] != 1 {
		t.Fatalf("reg[1] = %d, want 1", plc.regs[keyU32(1, 1)])
	}

	// String write & read back
	strTag := core.Tag{ID: "str", Name: "str", Address: "40003", Type: core.TypeString, Access: core.AccessRW, Config: map[string]interface{}{"length": 4}}
	if err := drv.WriteTag(context.Background(), strTag, "Edge"); err != nil {
		t.Fatalf("WriteTag string: %v", err)
	}

	// Invert decimal write & read back
	decTag := core.Tag{ID: "dec", Name: "dec", Address: "40007", Type: core.TypeInt16, Access: core.AccessRW, Decimal: 0.1}
	if err := drv.WriteTag(context.Background(), decTag, 23.5); err != nil {
		t.Fatalf("WriteTag decimal: %v", err)
	}
	if plc.regs[keyU32(1, 6)] != 235 {
		t.Fatalf("reg[6] = %d, want 235", plc.regs[keyU32(1, 6)])
	}

	vals, err := drv.ReadTags(context.Background(), []core.Tag{strTag, decTag})
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if vals[0].Value != "Edge" {
		t.Fatalf("string read back = %#v, want %q", vals[0].Value, "Edge")
	}
	if vals[1].Value != 23.5 {
		t.Fatalf("decimal read back = %#v, want 23.5", vals[1].Value)
	}
}

func TestReadTagsExceptionIsolationKeepsConnectionHealthy(t *testing.T) {
	plc := newMockModbusPLC()
	plc.failAddr[keyU32(1, 99)] = 0x02 // 40100 -> illegal data address
	plc.regs[keyU32(1, 199)] = 42     // 40200 -> healthy span

	host, port := plc.start(t)
	drv, err := NewDriver(context.Background(), "m3", core.DriverConfig{
		ReconnectDelay: 5 * time.Second,
		Config:         map[string]interface{}{"host": host, "port": port, "unitId": 1},
	})
	if err != nil {
		t.Fatalf("NewDriver: %v", err)
	}
	defer func() { _ = drv.Disconnect() }()

	badTag := core.Tag{ID: "bad", Name: "bad", Address: "40100", Type: core.TypeInt16}
	goodTag := core.Tag{ID: "ok", Name: "ok", Address: "40200", Type: core.TypeInt16}

	vals, err := drv.ReadTags(context.Background(), []core.Tag{badTag, goodTag})
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if vals[0].Quality != core.QualityBad || !strings.Contains(vals[0].Error, "exception") {
		t.Fatalf("expected bad quality with exception for badTag, got %+v", vals[0])
	}
	if vals[1].Quality != core.QualityGood || vals[1].Value != int16(42) {
		t.Fatalf("expected goodTag=42, got %+v", vals[1])
	}

	status := drv.Status()
	if !status.Connected {
		t.Fatal("expected TCP connection to remain connected after protocol exception")
	}
	if status.Stats["err.exception"] != 1 {
		t.Fatalf("expected err.exception=1, got %+v", status.Stats)
	}

	// Verify next read succeeds immediately (no reconnectDelay cooldown)
	vals2, err := drv.ReadTags(context.Background(), []core.Tag{goodTag})
	if err != nil || vals2[0].Quality != core.QualityGood || vals2[0].Value != int16(42) {
		t.Fatalf("expected immediate subsequent read to succeed, got (%+v, %v)", vals2, err)
	}
}
