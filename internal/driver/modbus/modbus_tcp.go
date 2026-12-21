// Package modbus 实现 Modbus TCP 与 Modbus RTU 南向驱动。
//
// 寄存器类型与功能码映射：
//   - 线圈 (0xxxxx):     读 FC01 / 写单 FC05 / 写多 FC15
//   - 离散输入 (1xxxxx): 读 FC02
//   - 输入寄存器 (3xxxxx): 读 FC04
//   - 保持寄存器 (4xxxxx): 读 FC03 / 写单 FC06 / 写多 FC16
//
// 性能优化（不同于按点轮询的"天真的 Modbus"实现）：
//   - 按 (Area, UnitId) 把点位分组
//   - 同区域连续地址合并为单次多寄存器读/写
//   - 离散读取区间之间的 gap 通过多次请求补齐
package modbus

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/pkg/modbuslib"
)

// DriverName 驱动名。
const DriverName = "modbus-tcp"

// driverImpl Modbus TCP 驱动实例。
type driverImpl struct {
	name           string
	cfg            ModbusConfig
	mu             sync.Mutex
	client         busClient
	openClient     func(ModbusConfig) (busClient, error)
	stats          map[string]int64
	traceHook      func(direction string, frame []byte, note string)
	compiledGroups map[string]compiledModbusGroup

	reconnectDelay time.Duration
	nextConnect    time.Time
	lastError      string
	lastTime       time.Time
}

type compiledModbusGroup struct {
	tags      []core.Tag
	addresses map[string]modbuslib.Address
}

var (
	_ core.TagValidator   = (*driverImpl)(nil)
	_ core.GroupSyncer    = (*driverImpl)(nil)
	_ core.BatchTagWriter = (*driverImpl)(nil)
	_ core.PacketTracer   = (*driverImpl)(nil)
)

// busClient 是 TCP 与 RTU 客户端共用的读写面。
type busClient interface {
	SetTraceHook(hook modbuslib.TraceHook)
	Close() error
	Connected() bool
	ConnectContext(ctx context.Context) error
	ReadCoilsWithSlaveIDContext(ctx context.Context, slaveID byte, addr, quantity uint16) ([]byte, error)
	ReadDiscreteInputsWithSlaveIDContext(ctx context.Context, slaveID byte, addr, quantity uint16) ([]byte, error)
	ReadInputRegistersWithSlaveIDContext(ctx context.Context, slaveID byte, addr, quantity uint16) ([]byte, error)
	ReadHoldingRegistersWithSlaveIDContext(ctx context.Context, slaveID byte, addr, quantity uint16) ([]byte, error)
	WriteSingleCoilWithSlaveIDContext(ctx context.Context, slaveID byte, addr uint16, value uint16) error
	WriteMultipleCoilsWithSlaveIDContext(ctx context.Context, slaveID byte, addr uint16, values []bool) error
	WriteSingleRegisterWithSlaveIDContext(ctx context.Context, slaveID byte, addr uint16, value uint16) error
	WriteMultipleRegistersWithSlaveIDContext(ctx context.Context, slaveID byte, addr uint16, values []uint16) error
}

func openTCPClient(mc ModbusConfig) (busClient, error) {
	return modbuslib.NewTCPClient(mc.Host, mc.Port, mc.UnitID, mc.Timeout, mc.IdleTimeout), nil
}

// ModbusConfig Modbus TCP / RTU 连接配置。TCP 使用 Host/Port，RTU 使用串口参数。
type ModbusConfig struct {
	Host                 string        `json:"host"`                 // 设备 IP
	Port                 int           `json:"port"`                 // 端口（默认 502）
	UnitID               byte          `json:"unitId"`               // 从站号（默认 1）
	Timeout              time.Duration `json:"timeout"`              // 单次请求超时（默认 3s）
	IdleTimeout          time.Duration `json:"idleTimeout"`          // 连接空闲超时（默认 60s）
	ForceSingleWriteFC16 bool          `json:"forceSingleWriteFC16"` // 单保持寄存器写也强制使用 FC16
	SerialPort           string        `json:"serialPort"`
	Baud                 int           `json:"baud"`
	DataBits             int           `json:"dataBits"`
	Parity               string        `json:"parity"`
	StopBits             int           `json:"stopBits"`
	FrameDelay           time.Duration `json:"frameDelay"`
}

// NewDriver 通过注册表工厂函数创建驱动。
func NewDriver(ctx context.Context, name string, cfg core.DriverConfig) (core.SouthDriver, error) {
	mc, err := parseConfig(cfg.Config)
	if err != nil {
		return nil, err
	}
	if _, configured := cfg.Config["timeout"]; !configured && cfg.ReadTimeout > 0 {
		mc.Timeout = cfg.ReadTimeout
	}
	reconnectDelay := cfg.ReconnectDelay
	if reconnectDelay <= 0 {
		reconnectDelay = 5 * time.Second
	}
	return &driverImpl{
		name:           name,
		cfg:            mc,
		openClient:     openTCPClient,
		stats:          map[string]int64{},
		compiledGroups: map[string]compiledModbusGroup{},
		reconnectDelay: reconnectDelay,
	}, nil
}

// Register 把驱动工厂注册到 registry。
func Register(r *core.DriverRegistry) {
	r.RegisterExtension(Descriptor(), NewDriver)
}

// Descriptor 返回 Modbus TCP 内置插件描述符。
func Descriptor() core.ExtensionDescriptor {
	return core.ExtensionDescriptor{
		Type:         DriverName,
		Name:         "Modbus TCP",
		Description:  "通过 Modbus TCP 周期采集和写入设备点位",
		Version:      "1.0.0",
		Capabilities: []string{"polling", "read", "write", "batch-write", "validate-tag", "packet-trace"},
		ConnectionSchema: []core.ConfigField{
			{Key: "host", Label: "主机", Type: core.ConfigFieldText, Required: true, Placeholder: "127.0.0.1"},
			{Key: "port", Label: "端口", Type: core.ConfigFieldNumber, Required: true, DefaultValue: 502, Min: numberPointer(1), Max: numberPointer(65535)},
			{Key: "timeout", Label: "请求超时", Type: core.ConfigFieldText, DefaultValue: "3s", Placeholder: "3s"},
			{Key: "idleTimeout", Label: "空闲超时", Type: core.ConfigFieldText, DefaultValue: "60s", Placeholder: "60s"},
			{Key: "forceSingleWriteFC16", Label: "单寄存器强制 FC16", Type: core.ConfigFieldBoolean, DefaultValue: false, Description: "兼容不支持 FC06 的从站，写单个保持寄存器时也使用 FC16 (0x10)"},
		},
		ConfigSchema: modbusGroupSchema(),
		TagSchema:    modbusTagSchema(),
	}
}

func modbusGroupSchema() []core.ConfigField {
	return []core.ConfigField{
		{Key: "unitId", Label: "从站号", Type: core.ConfigFieldNumber, Required: true, DefaultValue: 1, Min: numberPointer(1), Max: numberPointer(255)},
	}
}

func modbusTagSchema() []core.ConfigField {
	return []core.ConfigField{
		{Key: "address", Label: "地址", Type: core.ConfigFieldText, Required: true, DefaultValue: "40001", Placeholder: "40001", Description: "按区域和偏移填写，保存为 30001/40001 这类 PLC 地址"},
		{Key: "byteOrder", Label: "字节序", Type: core.ConfigFieldSelect, Required: false, DefaultValue: "", Options: []core.ConfigOption{
			{Label: "AB", Value: "AB"}, {Label: "BA", Value: "BA"},
			{Label: "ABCD", Value: "ABCD"}, {Label: "BADC", Value: "BADC"}, {Label: "CDAB", Value: "CDAB"}, {Label: "DCBA", Value: "DCBA"},
			{Label: "ABCDEFGH", Value: "ABCDEFGH"}, {Label: "HGFEDCBA", Value: "HGFEDCBA"}, {Label: "GHEFCDAB", Value: "GHEFCDAB"}, {Label: "BADCFEHG", Value: "BADCFEHG"},
		}},
		{Key: "bit", Label: "位", Type: core.ConfigFieldNumber, Min: numberPointer(0), Max: numberPointer(15), Placeholder: "0-15 (可选)"},
		{Key: "length", Label: "长度(寄存器数)", Type: core.ConfigFieldNumber, DefaultValue: 1, Min: numberPointer(1), Max: numberPointer(100), Description: "读取 String/Bytes 类型时的寄存器个数（每个寄存器占2字节）"},
	}
}

func numberPointer(value float64) *float64 {
	return &value
}

func parseConfig(m map[string]interface{}) (ModbusConfig, error) {
	get := func(k string) string {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				return s
			}
			return fmt.Sprintf("%v", v)
		}
		return ""
	}
	host := get("host")
	if host == "" {
		return ModbusConfig{}, errors.New("modbus: host is required")
	}
	port := 502
	if p, ok := m["port"]; ok {
		switch v := p.(type) {
		case int:
			port = v
		case int32:
			port = int(v)
		case int64:
			port = int(v)
		case float64:
			port = int(v)
		}
	}
	unitID := byte(1)
	if u, ok := m["unitId"]; ok {
		switch v := u.(type) {
		case int:
			unitID = byte(v)
		case int32:
			unitID = byte(v)
		case int64:
			unitID = byte(v)
		case float64:
			unitID = byte(v)
		}
	}
	timeout := 3 * time.Second
	if t, ok := m["timeout"]; ok {
		if d, ok := parseDuration(t); ok {
			timeout = d
		}
	}
	idle := 60 * time.Second
	if t, ok := m["idleTimeout"]; ok {
		if d, ok := parseDuration(t); ok {
			idle = d
		}
	}
	return ModbusConfig{
		Host: host, Port: port, UnitID: unitID,
		Timeout: timeout, IdleTimeout: idle,
		ForceSingleWriteFC16: configBool(m, "forceSingleWriteFC16"),
	}, nil
}

func parseDuration(v interface{}) (time.Duration, bool) {
	switch x := v.(type) {
	case string:
		d, err := time.ParseDuration(x)
		return d, err == nil
	case int:
		return time.Duration(x) * time.Millisecond, true
	case int32:
		return time.Duration(x) * time.Millisecond, true
	case int64:
		return time.Duration(x) * time.Millisecond, true
	case float64:
		return time.Duration(x) * time.Millisecond, true
	}
	return 0, false
}

// Name 驱动名。
func (d *driverImpl) Name() string { return d.name }

// Connect 建立 TCP 连接。
func (d *driverImpl) Connect(ctx context.Context) error {
	d.mu.Lock()
	if d.client != nil && d.client.Connected() {
		d.mu.Unlock()
		return nil
	}
	if !d.nextConnect.IsZero() && time.Now().Before(d.nextConnect) {
		next := d.nextConnect
		d.mu.Unlock()
		return fmt.Errorf("modbus reconnect delayed until %s", next.Format(time.RFC3339))
	}
	if d.client == nil {
		if d.openClient == nil {
			d.openClient = openTCPClient
		}
		c, err := d.openClient(d.cfg)
		if err != nil {
			d.lastError = err.Error()
			d.lastTime = time.Now()
			d.mu.Unlock()
			return err
		}
		if d.traceHook != nil {
			hook := d.traceHook
			name := d.name
			c.SetTraceHook(func(dir string, frame []byte) {
				hook(dir, frame, name)
			})
		}
		d.client = c
	}
	client := d.client
	d.mu.Unlock()

	if err := client.ConnectContext(ctx); err != nil {
		d.mu.Lock()
		if ctx == nil || ctx.Err() == nil {
			d.nextConnect = time.Now().Add(d.reconnectDelay)
		}
		d.lastError = err.Error()
		d.lastTime = time.Now()
		d.mu.Unlock()
		if d.cfg.SerialPort != "" {
			return fmt.Errorf("modbus rtu connect: %w", err)
		}
		return fmt.Errorf("modbus tcp connect: %w", err)
	}
	d.mu.Lock()
	d.nextConnect = time.Time{}
	d.lastError = ""
	d.lastTime = time.Now()
	d.mu.Unlock()
	if d.cfg.SerialPort != "" {
		zap.L().Info("modbus rtu connected",
			zap.String("serialPort", d.cfg.SerialPort),
			zap.Int("baud", d.cfg.Baud),
			zap.Int("unitId", int(d.cfg.UnitID)))
	} else {
		zap.L().Info("modbus tcp connected",
			zap.String("host", d.cfg.Host),
			zap.Int("port", d.cfg.Port),
			zap.Int("unitId", int(d.cfg.UnitID)))
	}
	return nil
}

// SetTraceHook 实现 core.PacketTracer，实时监听底层 Modbus TCP 发送和接收原始报文。
func (d *driverImpl) SetTraceHook(fn func(direction string, frame []byte, note string)) {
	d.mu.Lock()
	d.traceHook = fn
	c := d.client
	d.mu.Unlock()
	if c != nil {
		if fn == nil {
			c.SetTraceHook(nil)
		} else {
			c.SetTraceHook(func(dir string, frame []byte) {
				fn(dir, frame, d.name)
			})
		}
	}
}

// Disconnect 断开连接。
func (d *driverImpl) Disconnect() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client != nil {
		_ = d.client.Close()
		d.client = nil
	}
	d.lastTime = time.Now()
	return nil
}

// Status 驱动状态。
func (d *driverImpl) Status() core.DriverStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	connected := d.client != nil && d.client.Connected()
	stats := make(map[string]int64, len(d.stats))
	for k, v := range d.stats {
		stats[k] = v
	}
	return core.DriverStatus{
		Connected: connected,
		LastError: d.lastError,
		LastTime:  d.lastTime,
		Stats:     stats,
	}
}

// ReadTags 读取一组点位。
// 把传入的 tags 按 (unitId, area) 分组后合并为若干次批量请求，再把结果映射回原顺序。
func (d *driverImpl) ReadTags(ctx context.Context, tags []core.Tag) ([]core.TagValue, error) {
	out := make([]core.TagValue, len(tags))
	for i, tag := range tags {
		out[i] = core.TagValue{TagID: tag.ID, Name: tag.Name}
		if tag.Access == core.AccessWO {
			out[i].Quality = core.QualityBad
			out[i].Error = "tag is write-only"
		}
	}

	groups := d.groupByUnitArea(tags, out)
	if len(groups) == 0 {
		return out, nil
	}

	d.mu.Lock()
	c := d.client
	d.mu.Unlock()
	if c == nil || !c.Connected() {
		if err := d.Connect(ctx); err != nil {
			for i := range out {
				if out[i].Quality == "" {
					out[i].Quality = core.QualityBad
					out[i].Error = err.Error()
				}
			}
			return out, nil
		}
		d.mu.Lock()
		c = d.client
		d.mu.Unlock()
	}
	if c == nil {
		for i := range out {
			if out[i].Quality == "" {
				out[i].Quality = core.QualityBad
				out[i].Error = "modbus: not connected"
			}
		}
		return out, nil
	}

	keys := make([]unitAreaKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].unitID != keys[j].unitID {
			return keys[i].unitID < keys[j].unitID
		}
		return keys[i].area < keys[j].area
	})

	var transportErr error
	for _, k := range keys {
		g := groups[k]
		if transportErr != nil {
			for _, item := range g.items {
				out[item.tagIdx].Quality = core.QualityBad
				out[item.tagIdx].Error = transportErr.Error()
			}
			continue
		}
		if err := d.readGroup(ctx, c, g, tags, out); err != nil {
			transportErr = err
		}
	}
	return out, nil
}

func (d *driverImpl) readGroup(ctx context.Context, c busClient, g readGroup, allTags []core.Tag, out []core.TagValue) error {
	items := g.items
	sortByOffset(items)
	spans := mergeSpans(items)
	for i, span := range spans {
		err := d.readSpan(ctx, c, g.unitID, g.area, span, allTags, out)
		if err == nil {
			continue
		}
		for _, item := range span.items {
			out[item.tagIdx].Quality = core.QualityBad
			out[item.tagIdx].Error = err.Error()
		}
		if !isProtocolException(err) {
			for _, rem := range spans[i+1:] {
				for _, item := range rem.items {
					out[item.tagIdx].Quality = core.QualityBad
					out[item.tagIdx].Error = err.Error()
				}
			}
			return err
		}
	}
	return nil
}

func (d *driverImpl) readSpan(ctx context.Context, c busClient, unitID byte, area modbuslib.Area, span readSpan, allTags []core.Tag, out []core.TagValue) error {
	length := span.end - span.start + 1
	var (
		raw []byte
		err error
	)
	switch area {
	case modbuslib.AreaCoil:
		raw, err = c.ReadCoilsWithSlaveIDContext(ctx, unitID, span.start, length)
	case modbuslib.AreaDiscreteInput:
		raw, err = c.ReadDiscreteInputsWithSlaveIDContext(ctx, unitID, span.start, length)
	case modbuslib.AreaInputRegister:
		raw, err = c.ReadInputRegistersWithSlaveIDContext(ctx, unitID, span.start, length)
	case modbuslib.AreaHolding:
		raw, err = c.ReadHoldingRegistersWithSlaveIDContext(ctx, unitID, span.start, length)
	default:
		return fmt.Errorf("unsupported area: %d", area)
	}
	if err != nil {
		d.recordIOError(ctx, c, err)
		return err
	}
	d.incOK(area)

	for _, it := range span.items {
		t := allTags[it.tagIdx]
		out[it.tagIdx] = decodeOne(t, area, raw, it.startInSpan, it.length)
	}
	return nil
}

// decodeOne 从 raw 缓冲区中按 tag 类型解码一个值。
func decodeOne(t core.Tag, area modbuslib.Area, raw []byte, startInSpan, length uint16) core.TagValue {
	out := core.TagValue{
		TagID:   t.ID,
		Name:    t.Name,
		Quality: core.QualityGood,
	}
	switch area {
	case modbuslib.AreaCoil, modbuslib.AreaDiscreteInput:
		bit := uint(startInSpan)
		if bit/8 >= uint(len(raw)) {
			out.Quality = core.QualityBad
			out.Error = "bit out of range"
			return out
		}
		v := (raw[bit/8] >> (bit % 8)) & 0x01
		out.Value = v == 1
	case modbuslib.AreaInputRegister, modbuslib.AreaHolding:
		regBytes := int(length) * 2
		off := int(startInSpan) * 2
		if off+regBytes > len(raw) {
			out.Quality = core.QualityBad
			out.Error = "register out of range"
			return out
		}
		slice := raw[off : off+regBytes]
		order := effectiveByteOrder(t.Type, t.ByteOrder)
		if t.Type == core.TypeBool {
			regVal, err := modbuslib.DecodeBytes(slice, order, true, false)
			if err != nil {
				out.Quality = core.QualityBad
				out.Error = err.Error()
				return out
			}
			u16, ok := regVal.(uint16)
			if !ok {
				out.Quality = core.QualityBad
				out.Error = "invalid register bool value"
				return out
			}
			bitIdx, hasBit, err := resolveTagBit(t)
			if err != nil {
				out.Quality = core.QualityBad
				out.Error = err.Error()
				return out
			}
			if hasBit {
				out.Value = ((u16 >> uint(bitIdx)) & 0x01) == 1
			} else {
				out.Value = u16 != 0
			}
			return out
		}
		v, err := decodeByType(t.Type, slice, order)
		if err != nil {
			out.Quality = core.QualityBad
			out.Error = err.Error()
			return out
		}
		out.Value = v
	}
	return out
}

func decodeByType(typ core.DataType, data []byte, order string) (interface{}, error) {
	switch typ {
	case core.TypeInt16:
		return modbuslib.DecodeBytes(data, order, false, false)
	case core.TypeUInt16:
		return modbuslib.DecodeBytes(data, order, true, false)
	case core.TypeInt32:
		return modbuslib.DecodeBytes(data, order, false, false)
	case core.TypeUInt32:
		return modbuslib.DecodeBytes(data, order, true, false)
	case core.TypeInt64:
		return modbuslib.DecodeBytes(data, order, false, false)
	case core.TypeUInt64:
		return modbuslib.DecodeBytes(data, order, true, false)
	case core.TypeFloat32:
		return modbuslib.DecodeBytes(data, order, false, true)
	case core.TypeFloat64:
		return modbuslib.DecodeBytes(data, order, false, true)
	case core.TypeString:
		return strings.TrimRight(string(data), "\x00"), nil
	case core.TypeBytes:
		out := make([]byte, len(data))
		copy(out, data)
		return out, nil
	}
	return nil, fmt.Errorf("unsupported type: %s", typ)
}

func effectiveByteOrder(typ core.DataType, configured string) string {
	trimmed := strings.ToUpper(strings.TrimSpace(configured))
	if trimmed != "" {
		return trimmed
	}
	switch typ {
	case core.TypeBool, core.TypeInt16, core.TypeUInt16:
		return "AB"
	case core.TypeInt32, core.TypeUInt32, core.TypeFloat32:
		return "ABCD"
	case core.TypeInt64, core.TypeUInt64, core.TypeFloat64:
		return "ABCDEFGH"
	default:
		return ""
	}
}

func resolveTagBit(t core.Tag) (int, bool, error) {
	if t.Config != nil {
		if raw, exists := t.Config["bit"]; exists && raw != nil {
			if s, isStr := raw.(string); isStr && strings.TrimSpace(s) == "" {
				// empty string means unset
			} else {
				b, ok := asInt(raw)
				if !ok || b < 0 || b > 15 {
					return 0, false, fmt.Errorf("modbus: invalid bit index %v (must be 0..15)", raw)
				}
				return b, true, nil
			}
		}
	}
	if t.Bit != 0 {
		if t.Bit < 0 || t.Bit > 15 {
			return 0, false, fmt.Errorf("modbus: invalid bit index %d (must be 0..15)", t.Bit)
		}
		return t.Bit, true, nil
	}
	return 0, false, nil
}

// ValidateTag 实现 core.TagValidator，在写入配置或批量导入时预先校验 Modbus 点位参数。
func (d *driverImpl) ValidateTag(tag core.Tag) error {
	t := tag
	t.ApplyConfig()
	if strings.TrimSpace(string(t.Address)) == "" {
		return errors.New("modbus: tag address is required")
	}
	addr, err := modbuslib.ParseAddress(strings.TrimSpace(string(t.Address)))
	if err != nil {
		return err
	}
	if _, err := d.tagUnitID(t); err != nil {
		return err
	}
	if _, _, err := resolveTagBit(t); err != nil {
		return err
	}
	if bo := strings.ToUpper(strings.TrimSpace(t.ByteOrder)); bo != "" {
		switch bo {
		case "AB", "BA", "ABCD", "BADC", "CDAB", "DCBA", "ABCDEFGH", "HGFEDCBA", "GHEFCDAB", "BADCFEHG":
		default:
			return fmt.Errorf("modbus: unsupported byteOrder %q", t.ByteOrder)
		}
	}
	if !addr.IsWrite() && (t.Access == core.AccessWO || t.Access == core.AccessRW) {
		return fmt.Errorf("modbus: address %s is read-only", t.Address)
	}
	if addr.Area == modbuslib.AreaCoil || addr.Area == modbuslib.AreaDiscreteInput {
		if t.Type != "" && t.Type != core.TypeBool {
			return fmt.Errorf("modbus: coil/discrete address %s requires bool type, got %s", t.Address, t.Type)
		}
		return nil
	}
	if t.Type != "" {
		if _, _, _, err := typeMeta(t.Type); err != nil {
			return err
		}
	}
	if (t.Type == core.TypeString || t.Type == core.TypeBytes) && t.Config != nil {
		if rawLen, ok := t.Config["length"]; ok && rawLen != nil {
			lenVal, ok := asInt(rawLen)
			if !ok || lenVal < 1 || lenVal > 123 {
				return fmt.Errorf("modbus: invalid register length %v (must be 1..123)", rawLen)
			}
		}
	}
	return nil
}

// SyncGroup 实现 core.GroupSyncer，预编译采集组内各点位地址索引。
func (d *driverImpl) SyncGroup(_ context.Context, group *core.Group, tags []*core.Tag) error {
	if group == nil || group.ID == "" {
		return nil
	}
	compiled := compiledModbusGroup{
		tags:      make([]core.Tag, 0, len(tags)),
		addresses: make(map[string]modbuslib.Address, len(tags)),
	}
	for _, t := range tags {
		if t == nil {
			continue
		}
		cp := *t
		cp.ApplyConfig()
		compiled.tags = append(compiled.tags, cp)
		if addr, err := modbuslib.ParseAddress(strings.TrimSpace(string(cp.Address))); err == nil {
			compiled.addresses[cp.ID] = addr
		}
	}
	d.mu.Lock()
	if d.compiledGroups == nil {
		d.compiledGroups = map[string]compiledModbusGroup{}
	}
	d.compiledGroups[group.ID] = compiled
	d.mu.Unlock()
	return nil
}

// RemoveGroup 实现 core.GroupSyncer，移除已停止采集组的预编译缓存。
func (d *driverImpl) RemoveGroup(_ context.Context, groupID string) error {
	d.mu.Lock()
	delete(d.compiledGroups, groupID)
	d.mu.Unlock()
	return nil
}

type preparedRegWrite struct {
	origIdx int
	unitID  byte
	offset  uint16
	words   []uint16
}

type preparedCoilWrite struct {
	origIdx int
	unitID  byte
	offset  uint16
	val     bool
}

type preparedFallbackWrite struct {
	origIdx int
	unitID  byte
	addr    modbuslib.Address
	tag     core.Tag
	value   interface{}
}

func (d *driverImpl) writeHoldingWord(ctx context.Context, c busClient, unitID byte, offset uint16, word uint16) error {
	if d.cfg.ForceSingleWriteFC16 {
		return c.WriteMultipleRegistersWithSlaveIDContext(ctx, unitID, offset, []uint16{word})
	}
	return c.WriteSingleRegisterWithSlaveIDContext(ctx, unitID, offset, word)
}

// WriteTags 实现 core.BatchTagWriter，对同从站且严格连续的保持寄存器写入合并为 FC16 请求，
// 对同从站且严格连续的线圈写入合并为 FC15 请求。
func (d *driverImpl) WriteTags(ctx context.Context, writes []core.TagWrite) []core.TagWriteResult {
	results := make([]core.TagWriteResult, len(writes))
	if len(writes) == 0 {
		return results
	}

	var regItems []preparedRegWrite
	var coilItems []preparedCoilWrite
	var fallback []preparedFallbackWrite

	for i, w := range writes {
		t := w.Tag
		t.ApplyConfig()
		results[i] = core.TagWriteResult{TagID: t.ID}
		if t.Access == core.AccessRO {
			results[i].Error = core.ErrTagReadOnly
			continue
		}
		addr, err := modbuslib.ParseAddress(strings.TrimSpace(string(t.Address)))
		if err != nil {
			results[i].Error = err
			continue
		}
		if !addr.IsWrite() {
			results[i].Error = fmt.Errorf("address %s is read-only", t.Address)
			continue
		}
		unitID, err := d.tagUnitID(t)
		if err != nil {
			results[i].Error = err
			continue
		}
		if addr.Area == modbuslib.AreaCoil {
			b, ok := toBool(w.Value)
			if !ok {
				results[i].Error = fmt.Errorf("cannot convert %T to coil bool", w.Value)
				continue
			}
			coilItems = append(coilItems, preparedCoilWrite{
				origIdx: i,
				unitID:  unitID,
				offset:  addr.Offset,
				val:     b,
			})
			continue
		}
		if addr.Area == modbuslib.AreaHolding {
			hasBit := false
			if t.Type == core.TypeBool {
				var bitErr error
				_, hasBit, bitErr = resolveTagBit(t)
				if bitErr != nil {
					results[i].Error = bitErr
					continue
				}
			}
			if !hasBit {
				words, err := encodeHoldingWords(t, w.Value)
				if err != nil {
					results[i].Error = err
					continue
				}
				regItems = append(regItems, preparedRegWrite{
					origIdx: i,
					unitID:  unitID,
					offset:  addr.Offset,
					words:   words,
				})
				continue
			}
		}
		fallback = append(fallback, preparedFallbackWrite{
			origIdx: i,
			unitID:  unitID,
			addr:    addr,
			tag:     t,
			value:   w.Value,
		})
	}

	if len(regItems) == 0 && len(coilItems) == 0 && len(fallback) == 0 {
		return results
	}

	d.mu.Lock()
	c := d.client
	d.mu.Unlock()
	if c == nil || !c.Connected() {
		if err := d.Connect(ctx); err != nil {
			for _, it := range regItems {
				results[it.origIdx].Error = err
			}
			for _, ci := range coilItems {
				results[ci.origIdx].Error = err
			}
			for _, fb := range fallback {
				results[fb.origIdx].Error = err
			}
			return results
		}
		d.mu.Lock()
		c = d.client
		d.mu.Unlock()
	}
	if c == nil {
		connErr := errors.New("modbus: not connected")
		for _, it := range regItems {
			results[it.origIdx].Error = connErr
		}
		for _, ci := range coilItems {
			results[ci.origIdx].Error = connErr
		}
		for _, fb := range fallback {
			results[fb.origIdx].Error = connErr
		}
		return results
	}

	sort.Slice(regItems, func(i, j int) bool {
		if regItems[i].unitID != regItems[j].unitID {
			return regItems[i].unitID < regItems[j].unitID
		}
		if regItems[i].offset != regItems[j].offset {
			return regItems[i].offset < regItems[j].offset
		}
		return regItems[i].origIdx < regItems[j].origIdx
	})

	const maxWriteBatchRegs = 123
	for start := 0; start < len(regItems); {
		batchUnit := regItems[start].unitID
		batchOffset := regItems[start].offset
		var batchWords []uint16
		batchWords = append(batchWords, regItems[start].words...)
		end := start + 1
		curEnd := batchOffset + uint16(len(regItems[start].words))

		for end < len(regItems) {
			next := regItems[end]
			if next.unitID != batchUnit || next.offset != curEnd {
				break
			}
			if len(batchWords)+len(next.words) > maxWriteBatchRegs {
				break
			}
			batchWords = append(batchWords, next.words...)
			curEnd += uint16(len(next.words))
			end++
		}

		var writeErr error
		if len(batchWords) == 1 {
			writeErr = d.writeHoldingWord(ctx, c, batchUnit, batchOffset, batchWords[0])
		} else {
			writeErr = c.WriteMultipleRegistersWithSlaveIDContext(ctx, batchUnit, batchOffset, batchWords)
		}
		if writeErr != nil {
			d.recordIOError(ctx, c, writeErr)
			for k := start; k < end; k++ {
				results[regItems[k].origIdx].Error = writeErr
			}
		} else {
			d.incOK(modbuslib.AreaHolding)
		}
		start = end
	}

	sort.Slice(coilItems, func(i, j int) bool {
		if coilItems[i].unitID != coilItems[j].unitID {
			return coilItems[i].unitID < coilItems[j].unitID
		}
		if coilItems[i].offset != coilItems[j].offset {
			return coilItems[i].offset < coilItems[j].offset
		}
		return coilItems[i].origIdx < coilItems[j].origIdx
	})

	const maxWriteBatchCoils = 1968
	for start := 0; start < len(coilItems); {
		batchUnit := coilItems[start].unitID
		batchOffset := coilItems[start].offset
		batchVals := []bool{coilItems[start].val}
		end := start + 1
		curEnd := batchOffset + 1

		for end < len(coilItems) {
			next := coilItems[end]
			if next.unitID != batchUnit || next.offset != curEnd {
				break
			}
			if len(batchVals)+1 > maxWriteBatchCoils {
				break
			}
			batchVals = append(batchVals, next.val)
			curEnd++
			end++
		}

		var writeErr error
		if len(batchVals) == 1 {
			var u uint16
			if batchVals[0] {
				u = 0xFF00
			}
			writeErr = c.WriteSingleCoilWithSlaveIDContext(ctx, batchUnit, batchOffset, u)
		} else {
			writeErr = c.WriteMultipleCoilsWithSlaveIDContext(ctx, batchUnit, batchOffset, batchVals)
		}
		if writeErr != nil {
			d.recordIOError(ctx, c, writeErr)
			for k := start; k < end; k++ {
				results[coilItems[k].origIdx].Error = writeErr
			}
		} else {
			d.incOK(modbuslib.AreaCoil)
		}
		start = end
	}

	for _, fb := range fallback {
		if err := d.writeOne(ctx, c, fb.unitID, fb.addr, fb.tag, fb.value); err != nil {
			results[fb.origIdx].Error = err
		}
	}
	return results
}

func encodeHoldingWords(t core.Tag, value interface{}) ([]uint16, error) {
	order := effectiveByteOrder(t.Type, t.ByteOrder)
	switch t.Type {
	case core.TypeBool:
		b, ok := toBool(value)
		if !ok {
			return nil, fmt.Errorf("cannot convert %T to bool", value)
		}
		var regVal uint16
		if b {
			regVal = 1
		}
		bs, err := modbuslib.EncodeBytes(regVal, order, true, false, 2)
		if err != nil {
			return nil, err
		}
		return []uint16{binaryBigEndianU16(bs)}, nil
	case core.TypeString:
		s, ok := value.(string)
		if !ok {
			s = fmt.Sprintf("%v", value)
		}
		nBytes := int(registerCount(t)) * 2
		buf := make([]byte, nBytes)
		copy(buf, []byte(s))
		return bytesToU16(buf), nil
	case core.TypeBytes:
		rawBytes, err := toBytes(value)
		if err != nil {
			return nil, err
		}
		nBytes := int(registerCount(t)) * 2
		buf := make([]byte, nBytes)
		copy(buf, rawBytes)
		return bytesToU16(buf), nil
	default:
		size, isFloat, isUnsigned, err := typeMeta(t.Type)
		if err != nil {
			return nil, err
		}
		bs, err := modbuslib.EncodeBytes(value, order, isUnsigned, isFloat, size)
		if err != nil {
			return nil, err
		}
		return bytesToU16(bs), nil
	}
}

// WriteTag 写单个点位。
func (d *driverImpl) WriteTag(ctx context.Context, t core.Tag, value interface{}) error {
	if t.Access == core.AccessRO {
		return core.ErrTagReadOnly
	}
	d.mu.Lock()
	c := d.client
	d.mu.Unlock()
	if c == nil || !c.Connected() {
		if err := d.Connect(ctx); err != nil {
			return err
		}
		d.mu.Lock()
		c = d.client
		d.mu.Unlock()
	}
	if c == nil {
		return errors.New("modbus: not connected")
	}
	addr, err := modbuslib.ParseAddress(string(t.Address))
	if err != nil {
		return err
	}
	if !addr.IsWrite() {
		return fmt.Errorf("address %s is read-only", t.Address)
	}

	unitID, err := d.tagUnitID(t)
	if err != nil {
		return err
	}

	return d.writeOne(ctx, c, unitID, addr, t, value)
}

func (d *driverImpl) writeOne(ctx context.Context, c busClient, unitID byte, addr modbuslib.Address, t core.Tag, value interface{}) error {
	switch addr.Area {
	case modbuslib.AreaCoil:
		b, ok := toBool(value)
		if !ok {
			return fmt.Errorf("cannot convert %T to coil bool", value)
		}
		var u uint16
		if b {
			u = 0xFF00
		}
		if err := c.WriteSingleCoilWithSlaveIDContext(ctx, unitID, addr.Offset, u); err != nil {
			d.recordIOError(ctx, c, err)
			return err
		}
	case modbuslib.AreaHolding:
		order := effectiveByteOrder(t.Type, t.ByteOrder)
		switch t.Type {
		case core.TypeBool:
			b, ok := toBool(value)
			if !ok {
				return fmt.Errorf("cannot convert %T to bool", value)
			}
			bitIdx, hasBit, err := resolveTagBit(t)
			if err != nil {
				return err
			}
			var regVal uint16
			if hasBit {
				curRaw, err := c.ReadHoldingRegistersWithSlaveIDContext(ctx, unitID, addr.Offset, 1)
				if err != nil {
					d.recordIOError(ctx, c, err)
					return err
				}
				decoded, err := modbuslib.DecodeBytes(curRaw, order, true, false)
				if err != nil {
					return err
				}
				curU16, _ := decoded.(uint16)
				if b {
					regVal = curU16 | (1 << uint(bitIdx))
				} else {
					regVal = curU16 &^ (1 << uint(bitIdx))
				}
			} else if b {
				regVal = 1
			}
			bs, err := modbuslib.EncodeBytes(regVal, order, true, false, 2)
			if err != nil {
				return err
			}
			if err := d.writeHoldingWord(ctx, c, unitID, addr.Offset, binaryBigEndianU16(bs)); err != nil {
				d.recordIOError(ctx, c, err)
				return err
			}
		case core.TypeString:
			s, ok := value.(string)
			if !ok {
				s = fmt.Sprintf("%v", value)
			}
			nBytes := int(registerCount(t)) * 2
			buf := make([]byte, nBytes)
			copy(buf, []byte(s))
			regs := bytesToU16(buf)
			if len(regs) == 1 {
				if err := d.writeHoldingWord(ctx, c, unitID, addr.Offset, regs[0]); err != nil {
					d.recordIOError(ctx, c, err)
					return err
				}
			} else {
				if err := c.WriteMultipleRegistersWithSlaveIDContext(ctx, unitID, addr.Offset, regs); err != nil {
					d.recordIOError(ctx, c, err)
					return err
				}
			}
		case core.TypeBytes:
			rawBytes, err := toBytes(value)
			if err != nil {
				return err
			}
			nBytes := int(registerCount(t)) * 2
			buf := make([]byte, nBytes)
			copy(buf, rawBytes)
			regs := bytesToU16(buf)
			if len(regs) == 1 {
				if err := d.writeHoldingWord(ctx, c, unitID, addr.Offset, regs[0]); err != nil {
					d.recordIOError(ctx, c, err)
					return err
				}
			} else {
				if err := c.WriteMultipleRegistersWithSlaveIDContext(ctx, unitID, addr.Offset, regs); err != nil {
					d.recordIOError(ctx, c, err)
					return err
				}
			}
		default:
			size, isFloat, isUnsigned, err := typeMeta(t.Type)
			if err != nil {
				return err
			}
			bs, err := modbuslib.EncodeBytes(value, order, isUnsigned, isFloat, size)
			if err != nil {
				return err
			}
			if size <= 2 {
				if err := d.writeHoldingWord(ctx, c, unitID, addr.Offset, binaryBigEndianU16(bs)); err != nil {
					d.recordIOError(ctx, c, err)
					return err
				}
			} else {
				regs := bytesToU16(bs)
				if err := c.WriteMultipleRegistersWithSlaveIDContext(ctx, unitID, addr.Offset, regs); err != nil {
					d.recordIOError(ctx, c, err)
					return err
				}
			}
		}
	default:
		return fmt.Errorf("area %d is not writable", addr.Area)
	}
	d.incOK(addr.Area)
	return nil
}

func toBool(v interface{}) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case int:
		return x != 0, true
	case int16:
		return x != 0, true
	case int32:
		return x != 0, true
	case int64:
		return x != 0, true
	case uint16:
		return x != 0, true
	case uint32:
		return x != 0, true
	case uint64:
		return x != 0, true
	case float32:
		return x != 0, true
	case float64:
		return x != 0, true
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		switch s {
		case "1", "true", "on", "yes":
			return true, true
		case "0", "false", "off", "no":
			return false, true
		}
	}
	return false, false
}

func toBytes(v interface{}) ([]byte, error) {
	switch x := v.(type) {
	case []byte:
		out := make([]byte, len(x))
		copy(out, x)
		return out, nil
	case string:
		clean := strings.ReplaceAll(strings.TrimSpace(x), " ", "")
		clean = strings.TrimPrefix(clean, "0x")
		clean = strings.TrimPrefix(clean, "0X")
		if b, err := hex.DecodeString(clean); err == nil {
			return b, nil
		}
		return []byte(x), nil
	default:
		return nil, fmt.Errorf("cannot convert %T to bytes", v)
	}
}

func typeMeta(t core.DataType) (int, bool, bool, error) {
	switch t {
	case core.TypeBool, core.TypeInt16, core.TypeUInt16:
		return 2, false, t == core.TypeUInt16, nil
	case core.TypeInt32, core.TypeUInt32, core.TypeFloat32:
		return 4, t == core.TypeFloat32, t == core.TypeUInt32, nil
	case core.TypeInt64, core.TypeUInt64, core.TypeFloat64:
		return 8, t == core.TypeFloat64, t == core.TypeUInt64, nil
	case core.TypeString, core.TypeBytes:
		return 2, false, false, nil
	}
	return 0, false, false, fmt.Errorf("unsupported write type: %s", t)
}

type unitAreaKey struct {
	unitID byte
	area   modbuslib.Area
}

type readGroup struct {
	unitID byte
	area   modbuslib.Area
	items  []readItem
}

type readItem struct {
	tagIdx      int
	offset      uint16
	length      uint16
	startInSpan uint16
}

type readSpan struct {
	start uint16
	end   uint16
	items []readItem
}

func (d *driverImpl) tagUnitID(t core.Tag) (byte, error) {
	if t.Config != nil {
		if raw, ok := t.Config["unitId"]; ok && raw != nil {
			if s, isStr := raw.(string); isStr && strings.TrimSpace(s) == "" {
				return d.cfg.UnitID, nil
			}
			uVal, ok := asInt(raw)
			if !ok || uVal < 0 || uVal > 255 {
				return 0, fmt.Errorf("modbus: invalid unitId %v (must be 0..255)", raw)
			}
			return byte(uVal), nil
		}
	}
	return d.cfg.UnitID, nil
}

func (d *driverImpl) groupByUnitArea(tags []core.Tag, out []core.TagValue) map[unitAreaKey]readGroup {
	groups := map[unitAreaKey]readGroup{}
	for i, t := range tags {
		if t.Access == core.AccessWO {
			continue
		}
		unitID, err := d.tagUnitID(t)
		if err != nil {
			out[i].Quality = core.QualityBad
			out[i].Error = err.Error()
			continue
		}
		addr, err := modbuslib.ParseAddress(string(t.Address))
		if err != nil {
			out[i].Quality = core.QualityBad
			out[i].Error = err.Error()
			continue
		}
		length := registerCount(t)
		key := unitAreaKey{unitID: unitID, area: addr.Area}
		g := groups[key]
		g.unitID = unitID
		g.area = addr.Area
		g.items = append(g.items, readItem{
			tagIdx: i,
			offset: addr.Offset,
			length: length,
		})
		groups[key] = g
	}
	return groups
}

func registerCount(t core.Tag) uint16 {
	switch t.Type {
	case core.TypeInt16, core.TypeUInt16, core.TypeBool:
		return 1
	case core.TypeInt32, core.TypeUInt32, core.TypeFloat32:
		return 2
	case core.TypeInt64, core.TypeUInt64, core.TypeFloat64:
		return 4
	case core.TypeString, core.TypeBytes:
		if lenVal, ok := asInt(t.Config["length"]); ok && lenVal > 0 {
			return uint16(lenVal)
		}
		return 1
	}
	return 1
}

// asInt 将任意基础数据类型转换为整型。
func asInt(v interface{}) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int32:
		return int(x), true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return i, true
		}
	}
	return 0, false
}

func sortByOffset(items []readItem) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j-1].offset > items[j].offset; j-- {
			items[j-1], items[j] = items[j], items[j-1]
		}
	}
}

const maxSpanRegs = 120

func mergeSpans(items []readItem) []readSpan {
	var out []readSpan
	if len(items) == 0 {
		return out
	}
	cur := readSpan{start: items[0].offset, end: items[0].offset + items[0].length - 1}
	cur.items = append(cur.items, items[0])
	for i := 1; i < len(items); i++ {
		it := items[i]
		newEnd := it.offset + it.length - 1
		if it.offset <= cur.end+8 && (newEnd-cur.start+1) <= maxSpanRegs {
			if newEnd > cur.end {
				cur.end = newEnd
			}
			cur.items = append(cur.items, it)
		} else {
			finalizeSpan(&cur)
			out = append(out, cur)
			cur = readSpan{start: it.offset, end: newEnd}
			cur.items = append(cur.items, it)
		}
	}
	finalizeSpan(&cur)
	out = append(out, cur)
	return out
}

func finalizeSpan(s *readSpan) {
	for i := range s.items {
		s.items[i].startInSpan = s.items[i].offset - s.start
	}
}

func isProtocolException(err error) bool {
	var exc *modbuslib.ExceptionError
	return errors.As(err, &exc)
}

func (d *driverImpl) recordIOError(ctx context.Context, c busClient, err error) {
	if isProtocolException(err) {
		d.mu.Lock()
		d.stats["err.exception"]++
		d.stats["err"]++
		d.lastError = err.Error()
		d.lastTime = time.Now()
		d.mu.Unlock()
		return
	}
	d.mu.Lock()
	d.stats["err"]++
	d.lastError = err.Error()
	d.lastTime = time.Now()
	if ctx == nil || ctx.Err() == nil {
		if c != nil {
			_ = c.Close()
		}
		if d.client == c {
			d.client = nil
		}
		d.nextConnect = time.Now().Add(d.reconnectDelay)
	}
	d.mu.Unlock()
}

func (d *driverImpl) incOK(area modbuslib.Area) {
	d.mu.Lock()
	d.stats[fmt.Sprintf("ok.%d", area)]++
	d.lastError = ""
	d.lastTime = time.Now()
	d.mu.Unlock()
}

func (d *driverImpl) incErr(err error) {
	d.mu.Lock()
	d.stats["err"]++
	d.lastError = err.Error()
	d.lastTime = time.Now()
	d.mu.Unlock()
}

func binaryBigEndianU16(b []byte) uint16 {
	if len(b) < 2 {
		return 0
	}
	return uint16(b[0])<<8 | uint16(b[1])
}

func bytesToU16(b []byte) []uint16 {
	if len(b)%2 != 0 {
		pad := make([]byte, len(b)+1)
		copy(pad, b)
		b = pad
	}
	out := make([]uint16, len(b)/2)
	for i := 0; i < len(out); i++ {
		out[i] = uint16(b[i*2])<<8 | uint16(b[i*2+1])
	}
	return out
}
