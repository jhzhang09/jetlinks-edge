package main

import (
	"context"
	"encoding/binary"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jhzhang09/jetlinks-edge/pkg/pluginsdk"
)

type mockS7Server struct {
	ln       net.Listener
	mu       sync.Mutex
	dbs      map[uint16][]byte
	m        []byte
	iArea    []byte
	qArea    []byte
	pduSize  int
	conns    int32
	dropOnce atomic.Bool
}

func startMockS7Server(t *testing.T, pduSize int) *mockS7Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &mockS7Server{
		ln:      ln,
		dbs:     map[uint16][]byte{1: make([]byte, 256)},
		m:       make([]byte, 128),
		iArea:   make([]byte, 64),
		qArea:   make([]byte, 64),
		pduSize: pduSize,
	}
	t.Cleanup(func() { _ = ln.Close() })
	go s.acceptLoop()
	return s
}

func (s *mockS7Server) hostPort() (string, int) {
	host, portStr, _ := net.SplitHostPort(s.ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return host, port
}

func (s *mockS7Server) areaBuf(area byte, db uint16) []byte {
	switch area {
	case s7AreaDB:
		if s.dbs[db] == nil {
			s.dbs[db] = make([]byte, 256)
		}
		return s.dbs[db]
	case s7AreaM:
		return s.m
	case s7AreaI:
		return s.iArea
	case s7AreaQ:
		return s.qArea
	default:
		return nil
	}
}

func (s *mockS7Server) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		atomic.AddInt32(&s.conns, 1)
		go s.serveConn(conn)
	}
}

func (s *mockS7Server) serveConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	// Expect COTP CR.
	if _, err := readTPKT(conn); err != nil {
		return
	}
	cc := []byte{
		0x03, 0x00, 0x00, 0x16,
		0x11, 0xD0, 0x00, 0x01, 0x00, 0x01, 0x00,
		0xC0, 0x01, 0x0A,
		0xC1, 0x02, 0x01, 0x00,
		0xC2, 0x02, 0x01, 0x01,
	}
	if _, err := conn.Write(cc); err != nil {
		return
	}

	for {
		cotp, err := readTPKT(conn)
		if err != nil {
			return
		}
		if s.dropOnce.CompareAndSwap(true, false) {
			return
		}
		if len(cotp) < 13 {
			return
		}
		s7 := cotp[int(cotp[0])+1:]
		pduRef := binary.BigEndian.Uint16(s7[4:6])
		paramLen := int(binary.BigEndian.Uint16(s7[6:8]))
		dataLen := int(binary.BigEndian.Uint16(s7[8:10]))
		params := s7[10 : 10+paramLen]
		data := s7[10+paramLen : 10+paramLen+dataLen]

		var respParams, respData []byte
		switch params[0] {
		case s7FuncSetup:
			respParams = []byte{s7FuncSetup, 0x00, 0x00, 0x01, 0x00, 0x01, byte(s.pduSize >> 8), byte(s.pduSize)}
		case s7FuncReadVar:
			count := int(params[1])
			respParams = []byte{s7FuncReadVar, byte(count)}
			s.mu.Lock()
			for i := 0; i < count; i++ {
				spec := params[2+12*i : 2+12*(i+1)]
				tSize := spec[3]
				length := int(binary.BigEndian.Uint16(spec[4:6]))
				db := binary.BigEndian.Uint16(spec[6:8])
				area := spec[8]
				bitOff := int(spec[9])<<16 | int(spec[10])<<8 | int(spec[11])
				byteOff := bitOff / 8
				bitIdx := bitOff % 8
				buf := s.areaBuf(area, db)
				if buf == nil || byteOff >= len(buf) {
					respData = append(respData, 0x05, 0x00, 0x00, 0x00)
					continue
				}
				if tSize == s7SpecTransportBit {
					v := byte(0)
					if (buf[byteOff] & (1 << uint(bitIdx))) != 0 {
						v = 1
					}
					respData = append(respData, s7RetOK, s7DataTransportBit, 0x00, 0x01, v)
					if i < count-1 {
						respData = append(respData, 0x00)
					}
				} else {
					end := byteOff + length
					if end > len(buf) {
						respData = append(respData, 0x05, 0x00, 0x00, 0x00)
						continue
					}
					bitLen := uint16(length * 8)
					respData = append(respData, s7RetOK, s7DataTransportByte, byte(bitLen>>8), byte(bitLen))
					respData = append(respData, buf[byteOff:end]...)
					if i < count-1 && length%2 == 1 {
						respData = append(respData, 0x00)
					}
				}
			}
			s.mu.Unlock()
		case s7FuncWriteVar:
			count := int(params[1])
			respParams = []byte{s7FuncWriteVar, byte(count)}
			pos := 0
			s.mu.Lock()
			for i := 0; i < count; i++ {
				spec := params[2+12*i : 2+12*(i+1)]
				tSize := spec[3]
				length := int(binary.BigEndian.Uint16(spec[4:6]))
				db := binary.BigEndian.Uint16(spec[6:8])
				area := spec[8]
				bitOff := int(spec[9])<<16 | int(spec[10])<<8 | int(spec[11])
				byteOff := bitOff / 8
				bitIdx := bitOff % 8
				buf := s.areaBuf(area, db)
				dataLenField := int(binary.BigEndian.Uint16(data[pos+2 : pos+4]))
				pos += 4
				bLen := length
				if tSize == s7SpecTransportBit {
					bLen = 1
				} else if dataLenField%8 == 0 && dataLenField >= 8 {
					bLen = dataLenField / 8
				}
				payload := data[pos : pos+bLen]
				pos += bLen
				if i < count-1 && bLen%2 == 1 {
					pos++
				}
				if buf == nil || byteOff+bLen > len(buf) {
					respData = append(respData, 0x05)
					continue
				}
				if tSize == s7SpecTransportBit {
					if payload[0] != 0 {
						buf[byteOff] |= 1 << uint(bitIdx)
					} else {
						buf[byteOff] &^= 1 << uint(bitIdx)
					}
				} else {
					copy(buf[byteOff:byteOff+bLen], payload)
				}
				respData = append(respData, s7RetOK)
			}
			s.mu.Unlock()
		}

		total := 4 + 3 + 12 + len(respParams) + len(respData)
		pkt := make([]byte, total)
		pkt[0] = 0x03
		binary.BigEndian.PutUint16(pkt[2:4], uint16(total))
		pkt[4] = 0x02
		pkt[5] = 0xF0
		pkt[6] = 0x80
		pkt[7] = 0x32
		pkt[8] = 0x03
		binary.BigEndian.PutUint16(pkt[11:13], pduRef)
		binary.BigEndian.PutUint16(pkt[13:15], uint16(len(respParams)))
		binary.BigEndian.PutUint16(pkt[15:17], uint16(len(respData)))
		copy(pkt[19:], respParams)
		copy(pkt[19+len(respParams):], respData)
		if _, err := conn.Write(pkt); err != nil {
			return
		}
	}
}

func TestParseS7Address(t *testing.T) {
	valid := []struct {
		raw  string
		area byte
		db   uint16
		b    int
		bit  int
		len  int
		isB  bool
	}{
		{"DB1.DBX0.3", s7AreaDB, 1, 0, 3, 1, true},
		{"DB10.DBB4", s7AreaDB, 10, 4, 0, 1, false},
		{"DB2.DBW6", s7AreaDB, 2, 6, 0, 2, false},
		{"DB3.DBD8", s7AreaDB, 3, 8, 0, 4, false},
		{"DB3.DBL16", s7AreaDB, 3, 16, 0, 8, false},
		{"DB5.DBS20.12", s7AreaDB, 5, 20, 0, 12, false},
		{"M2.5", s7AreaM, 0, 2, 5, 1, true},
		{"MB3", s7AreaM, 0, 3, 0, 1, false},
		{"MW10", s7AreaM, 0, 10, 0, 2, false},
		{"MD20", s7AreaM, 0, 20, 0, 4, false},
		{"I0.1", s7AreaI, 0, 0, 1, 1, true},
		{"IW2", s7AreaI, 0, 2, 0, 2, false},
		{"Q1.7", s7AreaQ, 0, 1, 7, 1, true},
		{"QD4", s7AreaQ, 0, 4, 0, 4, false},
	}
	for _, tc := range valid {
		got, err := parseS7Address(tc.raw, "", 0)
		if err != nil {
			t.Fatalf("parseS7Address(%q): %v", tc.raw, err)
		}
		if got.Area != tc.area || got.DBNumber != tc.db || got.ByteAddr != tc.b || got.BitAddr != tc.bit || got.ByteLen != tc.len || got.IsBit != tc.isB {
			t.Fatalf("parseS7Address(%q) = %+v, want area=%x db=%d b=%d bit=%d len=%d isB=%v", tc.raw, got, tc.area, tc.db, tc.b, tc.bit, tc.len, tc.isB)
		}
	}
	for _, bad := range []string{"", "X0.0", "DB0.DBW0", "DB1.DBZ0", "M0.8", "DB1.DBS0.0"} {
		if _, err := parseS7Address(bad, "", 0); err == nil {
			t.Fatalf("expected error for invalid S7 address %q", bad)
		}
	}
}

func TestS7DriverBatchReadWriteChunkingAndReconnect(t *testing.T) {
	srv := startMockS7Server(t, 240)
	host, port := srv.hostPort()

	inst, err := newS7DriverInstance(map[string]interface{}{
		"host":    host,
		"port":    port,
		"rack":    0,
		"slot":    1,
		"pduSize": 240,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close() }()

	if err := inst.client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	tags := []pluginsdk.Tag{
		{ID: "t-bit", Name: "run", Address: "DB1.DBX0.2", Type: "bool", Access: pluginsdk.AccessRW},
		{ID: "t-word", Name: "count", Address: "MW10", Type: "int16", Access: pluginsdk.AccessRW},
		{ID: "t-real", Name: "temp", Address: "DB1.DBD4", Type: "float32", Access: pluginsdk.AccessRW},
		{ID: "t-str", Name: "label", Address: "DB1.DBS20.16", Type: "string", Access: pluginsdk.AccessRW},
		{ID: "t-ro", Name: "ro_in", Address: "IW0", Type: "uint16", Access: pluginsdk.AccessRO},
	}

	if err := inst.WriteTag(context.Background(), tags[4], 1); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected read-only rejection, got %v", err)
	}

	res := inst.WriteTags(context.Background(), []pluginsdk.TagWrite{
		{Tag: tags[0], Value: true},
		{Tag: tags[1], Value: 1234},
		{Tag: tags[2], Value: 36.5},
		{Tag: tags[3], Value: "LINE-A"},
	})
	for _, r := range res {
		if r.Error != "" {
			t.Fatalf("WriteTags item %s failed: %s", r.TagID, r.Error)
		}
	}

	// Force one reconnect before reading back.
	srv.dropOnce.Store(true)
	vals, err := inst.ReadTags(context.Background(), tags[:4])
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if vals[0].Quality != pluginsdk.QualityGood || vals[0].Value != true {
		t.Fatalf("unexpected bit value: %+v", vals[0])
	}
	if vals[1].Quality != pluginsdk.QualityGood || vals[1].Value != int16(1234) {
		t.Fatalf("unexpected int16 value: %+v", vals[1])
	}
	if vals[2].Quality != pluginsdk.QualityGood || vals[2].Value != float64(36.5) {
		t.Fatalf("unexpected float32 value: %+v", vals[2])
	}
	if vals[3].Quality != pluginsdk.QualityGood || vals[3].Value != "LINE-A" {
		t.Fatalf("unexpected string value: %+v", vals[3])
	}
	if atomic.LoadInt32(&srv.conns) < 2 {
		t.Fatalf("expected automatic reconnect, conns=%d", atomic.LoadInt32(&srv.conns))
	}

	// Verify PDU chunking splits > 20 items cleanly.
	many := make([]pluginsdk.Tag, 24)
	for i := range many {
		many[i] = pluginsdk.Tag{ID: "m" + strconv.Itoa(i), Name: "m" + strconv.Itoa(i), Address: "DB1.DBD" + strconv.Itoa(i*4), Type: "uint32", Access: pluginsdk.AccessRO}
	}
	manyVals, err := inst.ReadTags(context.Background(), many)
	if err != nil || len(manyVals) != 24 {
		t.Fatalf("chunked ReadTags failed: len=%d err=%v", len(manyVals), err)
	}
	for _, mv := range manyVals {
		if mv.Quality != pluginsdk.QualityGood {
			t.Fatalf("chunked item bad: %+v", mv)
		}
	}
}
