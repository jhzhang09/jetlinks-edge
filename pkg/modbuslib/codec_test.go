package modbuslib

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"strings"
	"testing"
	"time"
)

func TestRequestRejectsMismatchedTransactionID(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	defer func() { _ = server.Close() }()

	c := NewTCPClient("unused", 0, 1, time.Second, 0)
	c.conn = client
	go func() {
		request := make([]byte, 12)
		_, _ = io.ReadFull(server, request)
		response := []byte{0, 2, 0, 0, 0, 5, 1, 3, 2, 0, 1}
		_, _ = server.Write(response)
	}()

	if _, err := c.ReadHoldingRegisters(0, 1); err == nil {
		t.Fatal("expected mismatched transaction id to be rejected")
	}
}

func TestReadDiscreteInputsRejectsTruncatedBody(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	defer func() { _ = server.Close() }()

	c := NewTCPClient("unused", 0, 1, time.Second, 0)
	c.conn = client
	go func() {
		request := make([]byte, 12)
		_, _ = io.ReadFull(server, request)
		tid := binary.BigEndian.Uint16(request[:2])
		response := []byte{byte(tid >> 8), byte(tid), 0, 0, 0, 3, 1, 2, 2}
		_, _ = server.Write(response)
	}()

	if _, err := c.ReadDiscreteInputs(0, 1); err == nil {
		t.Fatal("expected truncated response to be rejected")
	}
}

func TestRequestResetsTCPConnectionOnLengthAndTIDMismatch(t *testing.T) {
	t.Run("tid mismatch resets conn", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = server.Close() }()

		c := NewTCPClient("unused", 0, 1, time.Second, 0)
		c.conn = client
		if !c.Connected() {
			t.Fatal("expected client to report connected")
		}
		go func() {
			req := make([]byte, 12)
			_, _ = io.ReadFull(server, req)
			_, _ = server.Write([]byte{0, 99, 0, 0, 0, 5, 1, 3, 2, 0, 1})
		}()

		if _, err := c.ReadHoldingRegisters(0, 1); err == nil {
			t.Fatal("expected TID mismatch error")
		}
		if c.Connected() {
			t.Fatal("expected connection to be closed and cleared after TID mismatch")
		}
	})

	t.Run("length mismatch resets conn", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = server.Close() }()

		c := NewTCPClient("unused", 0, 1, time.Second, 0)
		c.conn = client
		go func() {
			req := make([]byte, 12)
			_, _ = io.ReadFull(server, req)
			// plen=1 (too short; must be >= 2)
			_, _ = server.Write([]byte{0, 1, 0, 0, 0, 1, 1})
		}()

		if _, err := c.ReadHoldingRegisters(0, 1); err == nil {
			t.Fatal("expected invalid MBAP length error")
		}
		if c.Connected() {
			t.Fatal("expected connection to be closed and cleared after MBAP length mismatch")
		}
	})
}

func TestRequestPreservesConnOnExceptionAndCapturesTrace(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	defer func() { _ = server.Close() }()

	c := NewTCPClient("unused", 0, 1, time.Second, 0)
	c.conn = client

	var frames [][2]string
	c.SetTraceHook(func(dir string, frame []byte) {
		frames = append(frames, [2]string{dir, string(frame)})
	})

	go func() {
		req := make([]byte, 12)
		_, _ = io.ReadFull(server, req)
		tid := binary.BigEndian.Uint16(req[0:2])
		resp := []byte{byte(tid >> 8), byte(tid), 0, 0, 0, 3, 1, 0x83, 0x02}
		_, _ = server.Write(resp)
	}()

	_, err := c.ReadHoldingRegisters(0, 1)
	var exc *ExceptionError
	if !errors.As(err, &exc) {
		t.Fatalf("expected ExceptionError, got %v", err)
	}
	if exc.FunctionCode != 0x03 || exc.ExceptionCode != 0x02 {
		t.Fatalf("unexpected ExceptionError: %+v", exc)
	}
	if !c.Connected() {
		t.Fatal("expected TCP connection to remain healthy after protocol exception")
	}
	if len(frames) != 2 || frames[0][0] != "tx" || frames[1][0] != "rx" {
		t.Fatalf("expected tx and rx trace frames, got %d", len(frames))
	}
}

func TestEncodeDecodeRoundTripAllTypesAndByteOrders(t *testing.T) {
	orders2 := []string{"AB", "BA"}
	for _, order := range orders2 {
		enc, err := EncodeBytes(int16(-12345), order, false, false, 2)
		if err != nil {
			t.Fatalf("encode int16 %s: %v", order, err)
		}
		dec, err := DecodeBytes(enc, order, false, false)
		if err != nil {
			t.Fatalf("decode int16 %s: %v", order, err)
		}
		if got, ok := dec.(int16); !ok || got != -12345 {
			t.Fatalf("int16 %s round-trip got %#v (%T)", order, dec, dec)
		}

		encU, err := EncodeBytes(uint16(0xA1B2), order, true, false, 2)
		if err != nil {
			t.Fatalf("encode uint16 %s: %v", order, err)
		}
		decU, err := DecodeBytes(encU, order, true, false)
		if err != nil {
			t.Fatalf("decode uint16 %s: %v", order, err)
		}
		if got, ok := decU.(uint16); !ok || got != 0xA1B2 {
			t.Fatalf("uint16 %s round-trip got %#v (%T)", order, decU, decU)
		}
	}

	orders4 := []string{"ABCD", "BADC", "CDAB", "DCBA", "BCDA"}
	for _, order := range orders4 {
		enc, err := EncodeBytes(int32(-0x12345678), order, false, false, 4)
		if err != nil {
			t.Fatalf("encode int32 %s: %v", order, err)
		}
		dec, err := DecodeBytes(enc, order, false, false)
		if err != nil {
			t.Fatalf("decode int32 %s: %v", order, err)
		}
		if got, ok := dec.(int32); !ok || got != -0x12345678 {
			t.Fatalf("int32 %s round-trip got %#v (%T)", order, dec, dec)
		}

		encU, err := EncodeBytes(uint32(0x11223344), order, true, false, 4)
		if err != nil {
			t.Fatalf("encode uint32 %s: %v", order, err)
		}
		if order == "BCDA" && !bytes.Equal(encU, []byte{0x44, 0x11, 0x22, 0x33}) {
			t.Fatalf("uint32 BCDA encode = %x, want 44112233 (exact inverse of BCDA)", encU)
		}
		decU, err := DecodeBytes(encU, order, true, false)
		if err != nil {
			t.Fatalf("decode uint32 %s: %v", order, err)
		}
		if got, ok := decU.(uint32); !ok || got != 0x11223344 {
			t.Fatalf("uint32 %s round-trip got %#v (%T) (encoded=%x)", order, decU, decU, encU)
		}

		wantF32 := float32(-123.456)
		encF, err := EncodeBytes(wantF32, order, false, true, 4)
		if err != nil {
			t.Fatalf("encode float32 %s: %v", order, err)
		}
		decF, err := DecodeBytes(encF, order, false, true)
		if err != nil {
			t.Fatalf("decode float32 %s: %v", order, err)
		}
		if got, ok := decF.(float32); !ok || math.Float32bits(got) != math.Float32bits(wantF32) {
			t.Fatalf("float32 %s round-trip got %#v (%T)", order, decF, decF)
		}
	}

	orders8 := []string{"ABCDEFGH", "HGFEDCBA", "GHEFCDAB", "BADCFEHG"}
	for _, order := range orders8 {
		enc, err := EncodeBytes(int64(-0x0102030405060708), order, false, false, 8)
		if err != nil {
			t.Fatalf("encode int64 %s: %v", order, err)
		}
		dec, err := DecodeBytes(enc, order, false, false)
		if err != nil {
			t.Fatalf("decode int64 %s: %v", order, err)
		}
		if got, ok := dec.(int64); !ok || got != -0x0102030405060708 {
			t.Fatalf("int64 %s round-trip got %#v (%T)", order, dec, dec)
		}

		encU, err := EncodeBytes(uint64(0x1122334455667788), order, true, false, 8)
		if err != nil {
			t.Fatalf("encode uint64 %s: %v", order, err)
		}
		decU, err := DecodeBytes(encU, order, true, false)
		if err != nil {
			t.Fatalf("decode uint64 %s: %v", order, err)
		}
		if got, ok := decU.(uint64); !ok || got != 0x1122334455667788 {
			t.Fatalf("uint64 %s round-trip got %#v (%T)", order, decU, decU)
		}

		wantF64 := -987654.3210123
		encF, err := EncodeBytes(wantF64, order, false, true, 8)
		if err != nil {
			t.Fatalf("encode float64 %s: %v", order, err)
		}
		decF, err := DecodeBytes(encF, order, false, true)
		if err != nil {
			t.Fatalf("decode float64 %s: %v", order, err)
		}
		if got, ok := decF.(float64); !ok || math.Float64bits(got) != math.Float64bits(wantF64) {
			t.Fatalf("float64 %s round-trip got %#v (%T)", order, decF, decF)
		}
	}
}

func TestParseAddress5And6Digit(t *testing.T) {
	valid := []struct {
		in     string
		area   Area
		offset uint16
		str    string
	}{
		{"00001", AreaCoil, 0, "00001"},
		{"000001", AreaCoil, 0, "00001"},
		{"10001", AreaDiscreteInput, 0, "10001"},
		{"100001", AreaDiscreteInput, 0, "10001"},
		{"30001", AreaInputRegister, 0, "30001"},
		{"300001", AreaInputRegister, 0, "30001"},
		{"40001", AreaHolding, 0, "40001"},
		{"400001", AreaHolding, 0, "40001"},
		{"40100", AreaHolding, 99, "40100"},
		{"465536", AreaHolding, 65535, "465536"},
	}
	for _, tc := range valid {
		addr, err := ParseAddress(tc.in)
		if err != nil {
			t.Fatalf("ParseAddress(%q) unexpected error: %v", tc.in, err)
		}
		if addr.Area != tc.area || addr.Offset != tc.offset {
			t.Fatalf("ParseAddress(%q) = %+v, want area=%d offset=%d", tc.in, addr, tc.area, tc.offset)
		}
		if got := addr.String(); got != tc.str {
			t.Fatalf("Address.String() for %q = %q, want %q", tc.in, got, tc.str)
		}
	}

	invalid := []string{"", "1234", "20001", "40000", "400000", "465537", "4000001", "4000a"}
	for _, in := range invalid {
		if _, err := ParseAddress(in); err == nil {
			t.Fatalf("expected ParseAddress(%q) to fail", in)
		}
	}
}

func TestExceptionErrorExplainsFunctionAndCode(t *testing.T) {
	err := (&ExceptionError{FunctionCode: 0x03, ExceptionCode: 2}).Error()
	if !strings.Contains(err, "modbus exception: fc=3") || !strings.Contains(err, "code=2") {
		t.Fatalf("exception error = %q, want fc and code", err)
	}
	if !strings.Contains(err, "读保持寄存器") || !strings.Contains(err, "非法数据地址") {
		t.Fatalf("exception error = %q, want function and address meaning", err)
	}
}
