package main

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	s7AreaI  byte = 0x81
	s7AreaQ  byte = 0x82
	s7AreaM  byte = 0x83
	s7AreaDB byte = 0x84

	s7SpecTransportBit  byte = 0x01
	s7SpecTransportByte byte = 0x02

	s7DataTransportBit  byte = 0x03
	s7DataTransportByte byte = 0x04

	s7RetOK byte = 0xFF

	s7FuncReadVar  byte = 0x04
	s7FuncWriteVar byte = 0x05
	s7FuncSetup    byte = 0xF0

	s7MinPDU = 240
	s7MaxPDU = 960
)

type s7Addr struct {
	Raw       string
	Area      byte
	DBNumber  uint16
	ByteAddr  int
	BitAddr   int
	ByteLen   int
	IsBit     bool
	IsString  bool
	StringLen int
	DataType  string
}

func (a s7Addr) bitOffset() uint32 {
	return uint32(a.ByteAddr*8 + a.BitAddr)
}

func (a s7Addr) transportSize() byte {
	if a.IsBit {
		return s7SpecTransportBit
	}
	return s7SpecTransportByte
}

func (a s7Addr) specLen() uint16 {
	if a.IsBit {
		return 1
	}
	return uint16(a.ByteLen)
}

func parseS7Address(raw, dataType string, stringLen int) (s7Addr, error) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if s == "" {
		return s7Addr{}, errors.New("s7 address is empty")
	}
	dt := strings.ToLower(strings.TrimSpace(dataType))

	if strings.HasPrefix(s, "DB") {
		parts := strings.SplitN(s, ".", 2)
		if len(parts) != 2 {
			return s7Addr{}, fmt.Errorf("invalid S7 DB address %q (expected DB<n>.DBX/DBB/DBW/DBD/DBL/DBS...)", raw)
		}
		dbNum, err := strconv.Atoi(strings.TrimPrefix(parts[0], "DB"))
		if err != nil || dbNum < 1 || dbNum > 65535 {
			return s7Addr{}, fmt.Errorf("invalid S7 DB number in %q", raw)
		}
		off := parts[1]
		switch {
		case strings.HasPrefix(off, "DBX"):
			b, bit, err := parseByteBit(strings.TrimPrefix(off, "DBX"), raw)
			if err != nil {
				return s7Addr{}, err
			}
			return s7Addr{Raw: raw, Area: s7AreaDB, DBNumber: uint16(dbNum), ByteAddr: b, BitAddr: bit, ByteLen: 1, IsBit: true, DataType: dt}, nil
		case strings.HasPrefix(off, "DBS"):
			return parseDBString(raw, uint16(dbNum), strings.TrimPrefix(off, "DBS"), stringLen, dt)
		case strings.HasPrefix(off, "DBB"):
			b, err := parseNonNegInt(strings.TrimPrefix(off, "DBB"), raw)
			if err != nil {
				return s7Addr{}, err
			}
			return s7Addr{Raw: raw, Area: s7AreaDB, DBNumber: uint16(dbNum), ByteAddr: b, ByteLen: resolveByteLen(1, dt, stringLen), DataType: dt}, nil
		case strings.HasPrefix(off, "DBW"):
			b, err := parseNonNegInt(strings.TrimPrefix(off, "DBW"), raw)
			if err != nil {
				return s7Addr{}, err
			}
			return s7Addr{Raw: raw, Area: s7AreaDB, DBNumber: uint16(dbNum), ByteAddr: b, ByteLen: 2, DataType: dt}, nil
		case strings.HasPrefix(off, "DBD"):
			b, err := parseNonNegInt(strings.TrimPrefix(off, "DBD"), raw)
			if err != nil {
				return s7Addr{}, err
			}
			return s7Addr{Raw: raw, Area: s7AreaDB, DBNumber: uint16(dbNum), ByteAddr: b, ByteLen: 4, DataType: dt}, nil
		case strings.HasPrefix(off, "DBL"):
			b, err := parseNonNegInt(strings.TrimPrefix(off, "DBL"), raw)
			if err != nil {
				return s7Addr{}, err
			}
			return s7Addr{Raw: raw, Area: s7AreaDB, DBNumber: uint16(dbNum), ByteAddr: b, ByteLen: 8, DataType: dt}, nil
		default:
			return s7Addr{}, fmt.Errorf("unsupported S7 DB offset %q", raw)
		}
	}

	prefix := s[:1]
	var area byte
	switch prefix {
	case "M":
		area = s7AreaM
	case "I":
		area = s7AreaI
	case "Q":
		area = s7AreaQ
	default:
		return s7Addr{}, fmt.Errorf("unsupported S7 address area in %q", raw)
	}
	rest := s[1:]
	if len(rest) == 0 {
		return s7Addr{}, fmt.Errorf("invalid S7 address %q", raw)
	}
	switch rest[0] {
	case 'B':
		b, err := parseNonNegInt(rest[1:], raw)
		if err != nil {
			return s7Addr{}, err
		}
		return s7Addr{Raw: raw, Area: area, ByteAddr: b, ByteLen: resolveByteLen(1, dt, stringLen), DataType: dt}, nil
	case 'W':
		b, err := parseNonNegInt(rest[1:], raw)
		if err != nil {
			return s7Addr{}, err
		}
		return s7Addr{Raw: raw, Area: area, ByteAddr: b, ByteLen: 2, DataType: dt}, nil
	case 'D':
		b, err := parseNonNegInt(rest[1:], raw)
		if err != nil {
			return s7Addr{}, err
		}
		return s7Addr{Raw: raw, Area: area, ByteAddr: b, ByteLen: 4, DataType: dt}, nil
	case 'L':
		b, err := parseNonNegInt(rest[1:], raw)
		if err != nil {
			return s7Addr{}, err
		}
		return s7Addr{Raw: raw, Area: area, ByteAddr: b, ByteLen: 8, DataType: dt}, nil
	default:
		b, bit, err := parseByteBit(rest, raw)
		if err != nil {
			return s7Addr{}, err
		}
		return s7Addr{Raw: raw, Area: area, ByteAddr: b, BitAddr: bit, ByteLen: 1, IsBit: true, DataType: dt}, nil
	}
}

func parseDBString(raw string, dbNum uint16, tail string, fallbackLen int, dt string) (s7Addr, error) {
	parts := strings.Split(tail, ".")
	if len(parts) == 1 && fallbackLen > 0 {
		b, err := parseNonNegInt(parts[0], raw)
		if err != nil {
			return s7Addr{}, err
		}
		return s7Addr{Raw: raw, Area: s7AreaDB, DBNumber: dbNum, ByteAddr: b, ByteLen: fallbackLen, IsString: true, StringLen: fallbackLen, DataType: dt}, nil
	}
	if len(parts) != 2 {
		return s7Addr{}, fmt.Errorf("invalid S7 string address %q (expected DB<n>.DBS<byte>.<len>)", raw)
	}
	b, err := parseNonNegInt(parts[0], raw)
	if err != nil {
		return s7Addr{}, err
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil || n < 1 || n > 254 {
		return s7Addr{}, fmt.Errorf("invalid S7 string length in %q", raw)
	}
	return s7Addr{Raw: raw, Area: s7AreaDB, DBNumber: dbNum, ByteAddr: b, ByteLen: n, IsString: true, StringLen: n, DataType: dt}, nil
}

func parseNonNegInt(s, raw string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid byte offset in S7 address %q", raw)
	}
	return n, nil
}

func parseByteBit(s, raw string) (int, int, error) {
	parts := strings.Split(s, ".")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid S7 bit address %q (expected <byte>.<bit>)", raw)
	}
	b, err := parseNonNegInt(parts[0], raw)
	if err != nil {
		return 0, 0, err
	}
	bit, err := strconv.Atoi(parts[1])
	if err != nil || bit < 0 || bit > 7 {
		return 0, 0, fmt.Errorf("invalid bit index in S7 address %q (expected 0..7)", raw)
	}
	return b, bit, nil
}

func resolveByteLen(defaultLen int, dataType string, stringLen int) int {
	if stringLen > 0 && (dataType == "string" || dataType == "bytes") {
		return stringLen
	}
	return defaultLen
}

func parseTSAP(raw string) (uint16, bool, error) {
	trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "0x"), "0X")
	if trimmed == "" {
		return 0, false, nil
	}
	b, err := hex.DecodeString(trimmed)
	if err != nil || len(b) != 2 {
		return 0, false, fmt.Errorf("invalid TSAP %q (expected 4 hex chars e.g. 0100)", raw)
	}
	return binary.BigEndian.Uint16(b), true, nil
}

func clampPDU(n int) int {
	if n < s7MinPDU {
		return s7MinPDU
	}
	if n > s7MaxPDU {
		return s7MaxPDU
	}
	return n
}

func decodeS7Value(addr s7Addr, data []byte) (interface{}, error) {
	if addr.IsBit {
		if len(data) < 1 {
			return nil, errors.New("empty bit response")
		}
		return data[0] != 0, nil
	}
	if addr.IsString || addr.DataType == "string" {
		// Trim trailing null/space padding.
		trimmed := strings.TrimRight(string(data), "\x00 ")
		return trimmed, nil
	}
	if addr.DataType == "bytes" {
		cp := make([]byte, len(data))
		copy(cp, data)
		return cp, nil
	}
	switch addr.DataType {
	case "bool":
		if len(data) < 1 {
			return nil, errors.New("empty bool response")
		}
		return data[0] != 0, nil
	case "int16":
		if len(data) < 2 {
			return nil, fmt.Errorf("need 2 bytes for int16, got %d", len(data))
		}
		return int16(binary.BigEndian.Uint16(data)), nil
	case "uint16":
		if len(data) < 2 {
			return nil, fmt.Errorf("need 2 bytes for uint16, got %d", len(data))
		}
		return binary.BigEndian.Uint16(data), nil
	case "int32":
		if len(data) < 4 {
			return nil, fmt.Errorf("need 4 bytes for int32, got %d", len(data))
		}
		return int32(binary.BigEndian.Uint32(data)), nil
	case "uint32":
		if len(data) < 4 {
			return nil, fmt.Errorf("need 4 bytes for uint32, got %d", len(data))
		}
		return binary.BigEndian.Uint32(data), nil
	case "int64":
		if len(data) < 8 {
			return nil, fmt.Errorf("need 8 bytes for int64, got %d", len(data))
		}
		return int64(binary.BigEndian.Uint64(data)), nil
	case "uint64":
		if len(data) < 8 {
			return nil, fmt.Errorf("need 8 bytes for uint64, got %d", len(data))
		}
		return binary.BigEndian.Uint64(data), nil
	case "float32":
		if len(data) < 4 {
			return nil, fmt.Errorf("need 4 bytes for float32, got %d", len(data))
		}
		return float64(math.Float32frombits(binary.BigEndian.Uint32(data))), nil
	case "float64":
		if len(data) < 8 {
			return nil, fmt.Errorf("need 8 bytes for float64, got %d", len(data))
		}
		return math.Float64frombits(binary.BigEndian.Uint64(data)), nil
	default:
		switch len(data) {
		case 1:
			return uint16(data[0]), nil
		case 2:
			return binary.BigEndian.Uint16(data), nil
		case 4:
			return binary.BigEndian.Uint32(data), nil
		case 8:
			return binary.BigEndian.Uint64(data), nil
		default:
			cp := make([]byte, len(data))
			copy(cp, data)
			return cp, nil
		}
	}
}

func encodeS7Value(addr s7Addr, val interface{}) ([]byte, error) {
	if addr.IsBit {
		b, err := toBool(val)
		if err != nil {
			return nil, err
		}
		if b {
			return []byte{1}, nil
		}
		return []byte{0}, nil
	}
	if addr.IsString || addr.DataType == "string" {
		s := fmt.Sprint(val)
		buf := make([]byte, addr.ByteLen)
		copy(buf, []byte(s))
		return buf, nil
	}
	if addr.DataType == "bytes" {
		switch v := val.(type) {
		case []byte:
			buf := make([]byte, addr.ByteLen)
			copy(buf, v)
			return buf, nil
		case string:
			raw, err := hex.DecodeString(strings.TrimSpace(v))
			if err != nil {
				return nil, fmt.Errorf("decode hex bytes: %w", err)
			}
			buf := make([]byte, addr.ByteLen)
			copy(buf, raw)
			return buf, nil
		default:
			return nil, fmt.Errorf("unsupported bytes value %T", val)
		}
	}
	switch addr.ByteLen {
	case 1:
		f, err := toFloat64(val)
		if err != nil {
			return nil, err
		}
		return []byte{byte(int64(f))}, nil
	case 2:
		f, err := toFloat64(val)
		if err != nil {
			return nil, err
		}
		buf := make([]byte, 2)
		binary.BigEndian.PutUint16(buf, uint16(int32(f)))
		return buf, nil
	case 4:
		f, err := toFloat64(val)
		if err != nil {
			return nil, err
		}
		buf := make([]byte, 4)
		if addr.DataType == "float32" {
			binary.BigEndian.PutUint32(buf, math.Float32bits(float32(f)))
		} else {
			binary.BigEndian.PutUint32(buf, uint32(int64(f)))
		}
		return buf, nil
	case 8:
		f, err := toFloat64(val)
		if err != nil {
			return nil, err
		}
		buf := make([]byte, 8)
		if addr.DataType == "float64" {
			binary.BigEndian.PutUint64(buf, math.Float64bits(f))
		} else {
			binary.BigEndian.PutUint64(buf, uint64(int64(f)))
		}
		return buf, nil
	default:
		return nil, fmt.Errorf("unsupported write length %d for %q", addr.ByteLen, addr.Raw)
	}
}

func toBool(val interface{}) (bool, error) {
	switch v := val.(type) {
	case bool:
		return v, nil
	case float64:
		return v != 0, nil
	case int:
		return v != 0, nil
	case int64:
		return v != 0, nil
	case string:
		return strconv.ParseBool(strings.TrimSpace(v))
	default:
		return false, fmt.Errorf("cannot convert %T to bool", val)
	}
}

func toFloat64(val interface{}) (float64, error) {
	switch v := val.(type) {
	case float64:
		return v, nil
	case float32:
		return float64(v), nil
	case int:
		return float64(v), nil
	case int16:
		return float64(v), nil
	case int32:
		return float64(v), nil
	case int64:
		return float64(v), nil
	case uint16:
		return float64(v), nil
	case uint32:
		return float64(v), nil
	case uint64:
		return float64(v), nil
	case bool:
		if v {
			return 1, nil
		}
		return 0, nil
	case string:
		return strconv.ParseFloat(strings.TrimSpace(v), 64)
	default:
		return 0, fmt.Errorf("cannot convert %T to number", val)
	}
}

type s7Config struct {
	Host       string
	Port       int
	Rack       int
	Slot       int
	ConnType   int
	LocalTSAP  uint16
	RemoteTSAP uint16
	PDUSize    int
	Timeout    time.Duration
}

type s7ReadResult struct {
	Value interface{}
	Err   error
}

type s7WriteItem struct {
	Addr s7Addr
	Data []byte
}

type s7Client struct {
	cfg    s7Config
	mu     sync.Mutex
	conn   net.Conn
	pdu    int
	pduRef atomic.Uint32
}

func newS7Client(cfg s7Config) *s7Client {
	if cfg.Port <= 0 {
		cfg.Port = 102
	}
	if cfg.ConnType <= 0 {
		cfg.ConnType = 1
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	if cfg.PDUSize <= 0 {
		cfg.PDUSize = 480
	}
	cfg.PDUSize = clampPDU(cfg.PDUSize)
	return &s7Client{cfg: cfg, pdu: cfg.PDUSize}
}

func (c *s7Client) isConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn != nil
}

func (c *s7Client) Connect(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connectLocked(ctx)
}

func (c *s7Client) connectLocked(ctx context.Context) error {
	c.closeLocked()
	addr := net.JoinHostPort(c.cfg.Host, strconv.Itoa(c.cfg.Port))
	dialer := net.Dialer{Timeout: c.cfg.Timeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("dial s7 %s: %w", addr, err)
	}
	if err := c.handshake(conn); err != nil {
		_ = conn.Close()
		return err
	}
	c.conn = conn
	return nil
}

func (c *s7Client) closeLocked() {
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
}

func (c *s7Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closeLocked()
	return nil
}

func (c *s7Client) handshake(conn net.Conn) error {
	_ = conn.SetDeadline(time.Now().Add(c.cfg.Timeout))

	localTSAP := c.cfg.LocalTSAP
	if localTSAP == 0 {
		localTSAP = 0x0100
	}
	remoteTSAP := c.cfg.RemoteTSAP
	if remoteTSAP == 0 {
		remoteTSAP = uint16(c.cfg.ConnType)<<8 | uint16(c.cfg.Rack&0x07)<<5 | uint16(c.cfg.Slot&0x1F)
	}

	// ISO COTP CR packet wrapped in TPKT.
	cr := []byte{
		0x03, 0x00, 0x00, 0x16, // TPKT len=22
		0x11,       // COTP len=17
		0xE0,       // PDU type: CR
		0x00, 0x00, // dst ref
		0x00, 0x01, // src ref
		0x00,             // class/opt
		0xC0, 0x01, 0x0A, // TPDU size 1024
		0xC1, 0x02, byte(localTSAP >> 8), byte(localTSAP), // src TSAP
		0xC2, 0x02, byte(remoteTSAP >> 8), byte(remoteTSAP), // dst TSAP
	}
	if _, err := conn.Write(cr); err != nil {
		return fmt.Errorf("write COTP CR: %w", err)
	}
	cc, err := readTPKT(conn)
	if err != nil {
		return fmt.Errorf("read COTP CC: %w", err)
	}
	if len(cc) < 2 || cc[1] != 0xD0 {
		return fmt.Errorf("unexpected COTP CC response: %x", cc)
	}

	// S7 Setup Communication.
	params := []byte{
		s7FuncSetup, 0x00,
		0x00, 0x01, // maxAmqCaller
		0x00, 0x01, // maxAmqCallee
		byte(c.cfg.PDUSize >> 8), byte(c.cfg.PDUSize),
	}
	req := c.buildS7Job(params, nil)
	if _, err := conn.Write(req); err != nil {
		return fmt.Errorf("write S7 setup: %w", err)
	}
	s7Resp, err := readS7AckData(conn)
	if err != nil {
		return fmt.Errorf("read S7 setup ack: %w", err)
	}
	if len(s7Resp.params) < 8 || s7Resp.params[0] != s7FuncSetup {
		return fmt.Errorf("invalid S7 setup response params: %x", s7Resp.params)
	}
	negotiated := int(binary.BigEndian.Uint16(s7Resp.params[6:8]))
	if negotiated > 0 {
		if negotiated < c.cfg.PDUSize {
			c.pdu = clampPDU(negotiated)
		} else {
			c.pdu = c.cfg.PDUSize
		}
	}
	return nil
}

type s7AckPacket struct {
	params []byte
	data   []byte
}

func (c *s7Client) buildS7Job(params, data []byte) []byte {
	ref := uint16(c.pduRef.Add(1))
	total := 4 + 3 + 10 + len(params) + len(data)
	pkt := make([]byte, total)
	// TPKT
	pkt[0] = 0x03
	pkt[1] = 0x00
	binary.BigEndian.PutUint16(pkt[2:4], uint16(total))
	// COTP DT
	pkt[4] = 0x02
	pkt[5] = 0xF0
	pkt[6] = 0x80
	// S7 Header (Job)
	pkt[7] = 0x32
	pkt[8] = 0x01
	pkt[9] = 0x00
	pkt[10] = 0x00
	binary.BigEndian.PutUint16(pkt[11:13], ref)
	binary.BigEndian.PutUint16(pkt[13:15], uint16(len(params)))
	binary.BigEndian.PutUint16(pkt[15:17], uint16(len(data)))
	copy(pkt[17:], params)
	copy(pkt[17+len(params):], data)
	return pkt
}

func readTPKT(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	if hdr[0] != 0x03 {
		return nil, fmt.Errorf("invalid TPKT version 0x%02x", hdr[0])
	}
	total := int(binary.BigEndian.Uint16(hdr[2:4]))
	if total < 4 {
		return nil, fmt.Errorf("invalid TPKT length %d", total)
	}
	payload := make([]byte, total-4)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func readS7AckData(r io.Reader) (s7AckPacket, error) {
	cotp, err := readTPKT(r)
	if err != nil {
		return s7AckPacket{}, err
	}
	if len(cotp) < 3 {
		return s7AckPacket{}, fmt.Errorf("COTP DT too short: %d", len(cotp))
	}
	cotpLen := int(cotp[0]) + 1
	if len(cotp) < cotpLen+12 {
		return s7AckPacket{}, fmt.Errorf("S7 AckData too short: %d", len(cotp)-cotpLen)
	}
	s7 := cotp[cotpLen:]
	if s7[0] != 0x32 {
		return s7AckPacket{}, fmt.Errorf("unexpected S7 protocol id 0x%02x", s7[0])
	}
	if s7[1] != 0x03 {
		return s7AckPacket{}, fmt.Errorf("unexpected S7 ROSCTR 0x%02x", s7[1])
	}
	paramLen := int(binary.BigEndian.Uint16(s7[6:8]))
	dataLen := int(binary.BigEndian.Uint16(s7[8:10]))
	errClass := s7[10]
	errCode := s7[11]
	if errClass != 0 || errCode != 0 {
		return s7AckPacket{}, fmt.Errorf("S7 error class=0x%02x code=0x%02x", errClass, errCode)
	}
	body := s7[12:]
	if len(body) < paramLen+dataLen {
		return s7AckPacket{}, fmt.Errorf("S7 body truncated: got %d, want %d", len(body), paramLen+dataLen)
	}
	return s7AckPacket{
		params: body[:paramLen],
		data:   body[paramLen : paramLen+dataLen],
	}, nil
}

func encodeItemSpec(a s7Addr) []byte {
	spec := make([]byte, 12)
	spec[0] = 0x12
	spec[1] = 0x0A
	spec[2] = 0x10
	spec[3] = a.transportSize()
	binary.BigEndian.PutUint16(spec[4:6], a.specLen())
	binary.BigEndian.PutUint16(spec[6:8], a.DBNumber)
	spec[8] = a.Area
	off := a.bitOffset()
	spec[9] = byte(off >> 16)
	spec[10] = byte(off >> 8)
	spec[11] = byte(off)
	return spec
}

func paddedLen(n int) int {
	if n%2 == 1 {
		return n + 1
	}
	return n
}

func (c *s7Client) ReadItems(ctx context.Context, addrs []s7Addr) ([]s7ReadResult, error) {
	if len(addrs) == 0 {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	results := make([]s7ReadResult, len(addrs))
	for start := 0; start < len(addrs); {
		end := start
		reqLen := 12 // 10-byte S7 job header + 2-byte param header
		respLen := 14
		for end < len(addrs) {
			nextReq := reqLen + 12
			itemBytes := 1
			if !addrs[end].IsBit {
				itemBytes = addrs[end].ByteLen
			}
			nextResp := respLen + 4 + paddedLen(itemBytes)
			if end > start && (nextReq > c.pdu || nextResp > c.pdu) {
				break
			}
			reqLen = nextReq
			respLen = nextResp
			end++
		}
		chunk := addrs[start:end]
		chunkRes, err := c.readChunkWithRetryLocked(ctx, chunk)
		if err != nil {
			for i := start; i < end; i++ {
				results[i] = s7ReadResult{Err: err}
			}
		} else {
			copy(results[start:end], chunkRes)
		}
		start = end
	}
	return results, nil
}

func (c *s7Client) readChunkWithRetryLocked(ctx context.Context, chunk []s7Addr) ([]s7ReadResult, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if c.conn == nil {
			if err := c.connectLocked(ctx); err != nil {
				return nil, err
			}
		}
		res, err := c.readChunkLocked(chunk)
		if err == nil {
			return res, nil
		}
		lastErr = err
		c.closeLocked()
	}
	return nil, lastErr
}

func (c *s7Client) readChunkLocked(chunk []s7Addr) ([]s7ReadResult, error) {
	_ = c.conn.SetDeadline(time.Now().Add(c.cfg.Timeout))
	params := make([]byte, 2+12*len(chunk))
	params[0] = s7FuncReadVar
	params[1] = byte(len(chunk))
	for i, a := range chunk {
		copy(params[2+12*i:], encodeItemSpec(a))
	}
	if _, err := c.conn.Write(c.buildS7Job(params, nil)); err != nil {
		return nil, err
	}
	ack, err := readS7AckData(c.conn)
	if err != nil {
		return nil, err
	}
	out := make([]s7ReadResult, len(chunk))
	pos := 0
	for i, a := range chunk {
		if pos+4 > len(ack.data) {
			out[i] = s7ReadResult{Err: errors.New("truncated S7 read data item")}
			continue
		}
		retCode := ack.data[pos]
		tSize := ack.data[pos+1]
		rawLen := int(binary.BigEndian.Uint16(ack.data[pos+2 : pos+4]))
		pos += 4
		if retCode != s7RetOK {
			out[i] = s7ReadResult{Err: fmt.Errorf("S7 read item %q failed: code=0x%02x", a.Raw, retCode)}
			continue
		}
		byteLen := rawLen
		if tSize == s7DataTransportByte || tSize == s7DataTransportBit {
			if rawLen%8 == 0 && rawLen >= 8 {
				byteLen = rawLen / 8
			} else if tSize == s7DataTransportBit {
				byteLen = 1
			} else {
				byteLen = (rawLen + 7) / 8
			}
		}
		if pos+byteLen > len(ack.data) {
			out[i] = s7ReadResult{Err: fmt.Errorf("truncated payload for %q", a.Raw)}
			continue
		}
		val, dErr := decodeS7Value(a, ack.data[pos:pos+byteLen])
		out[i] = s7ReadResult{Value: val, Err: dErr}
		pos += byteLen
		if i < len(chunk)-1 && byteLen%2 == 1 && pos < len(ack.data) {
			pos++
		}
	}
	return out, nil
}

func (c *s7Client) WriteItems(ctx context.Context, items []s7WriteItem) []error {
	errs := make([]error, len(items))
	if len(items) == 0 {
		return errs
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	for start := 0; start < len(items); {
		end := start
		reqLen := 12
		for end < len(items) {
			nextReq := reqLen + 12 + 4 + paddedLen(len(items[end].Data))
			if end > start && nextReq > c.pdu {
				break
			}
			reqLen = nextReq
			end++
		}
		chunk := items[start:end]
		chunkErrs := c.writeChunkWithRetryLocked(ctx, chunk)
		copy(errs[start:end], chunkErrs)
		start = end
	}
	return errs
}

func (c *s7Client) writeChunkWithRetryLocked(ctx context.Context, chunk []s7WriteItem) []error {
	errs := make([]error, len(chunk))
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if c.conn == nil {
			if err := c.connectLocked(ctx); err != nil {
				for i := range errs {
					errs[i] = err
				}
				return errs
			}
		}
		res, transportErr := c.writeChunkLocked(chunk)
		if transportErr == nil {
			return res
		}
		lastErr = transportErr
		c.closeLocked()
	}
	for i := range errs {
		errs[i] = lastErr
	}
	return errs
}

func (c *s7Client) writeChunkLocked(chunk []s7WriteItem) ([]error, error) {
	_ = c.conn.SetDeadline(time.Now().Add(c.cfg.Timeout))
	params := make([]byte, 2+12*len(chunk))
	params[0] = s7FuncWriteVar
	params[1] = byte(len(chunk))

	var data []byte
	for i, item := range chunk {
		copy(params[2+12*i:], encodeItemSpec(item.Addr))
		tSize := s7DataTransportByte
		lengthField := uint16(len(item.Data) * 8)
		if item.Addr.IsBit {
			tSize = s7DataTransportBit
			lengthField = 1
		}
		hdr := [4]byte{0x00, tSize, byte(lengthField >> 8), byte(lengthField)}
		data = append(data, hdr[:]...)
		data = append(data, item.Data...)
		if i < len(chunk)-1 && len(item.Data)%2 == 1 {
			data = append(data, 0x00)
		}
	}
	if _, err := c.conn.Write(c.buildS7Job(params, data)); err != nil {
		return nil, err
	}
	ack, err := readS7AckData(c.conn)
	if err != nil {
		return nil, err
	}
	errs := make([]error, len(chunk))
	for i, item := range chunk {
		if i >= len(ack.data) {
			errs[i] = fmt.Errorf("missing S7 write ack for %q", item.Addr.Raw)
			continue
		}
		if ack.data[i] != s7RetOK {
			errs[i] = fmt.Errorf("S7 write item %q failed: code=0x%02x", item.Addr.Raw, ack.data[i])
		}
	}
	return errs, nil
}
