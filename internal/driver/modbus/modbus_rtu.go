package modbus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/pkg/modbuslib"
)

// Author: jhzhang
// Date: 2026-12-19

const RTUDriverName = "modbus-rtu"

// RegisterRTU 注册 Modbus RTU 串口驱动。点位地址和批量读与 TCP 共用同一套实现。
func RegisterRTU(r *core.DriverRegistry) {
	r.RegisterExtension(RTUDescriptor(), NewRTUDriver)
}

// RTUDescriptor 返回串口连接的动态表单。
func RTUDescriptor() core.ExtensionDescriptor {
	return core.ExtensionDescriptor{
		Type:         RTUDriverName,
		Name:         "Modbus RTU",
		Description:  "通过串口 Modbus RTU 周期采集和写入设备点位",
		Version:      "1.0.0",
		Capabilities: []string{"polling", "read", "write", "batch-write", "validate-tag", "packet-trace"},
		ConnectionSchema: []core.ConfigField{
			{Key: "serialPort", Label: "串口", Type: core.ConfigFieldText, Required: true, Placeholder: "/dev/ttyUSB0"},
			{Key: "baud", Label: "波特率", Type: core.ConfigFieldNumber, Required: true, DefaultValue: 9600, Min: numberPointer(300), Max: numberPointer(921600)},
			{Key: "dataBits", Label: "数据位", Type: core.ConfigFieldSelect, DefaultValue: "8", Options: []core.ConfigOption{{Label: "8", Value: "8"}, {Label: "7", Value: "7"}}},
			{Key: "parity", Label: "校验", Type: core.ConfigFieldSelect, DefaultValue: "none", Options: []core.ConfigOption{{Label: "无", Value: "none"}, {Label: "偶", Value: "even"}, {Label: "奇", Value: "odd"}}},
			{Key: "stopBits", Label: "停止位", Type: core.ConfigFieldSelect, DefaultValue: "1", Options: []core.ConfigOption{{Label: "1", Value: "1"}, {Label: "2", Value: "2"}}},
			{Key: "timeout", Label: "请求超时", Type: core.ConfigFieldText, DefaultValue: "3s", Placeholder: "3s"},
			{Key: "frameDelay", Label: "帧间静默", Type: core.ConfigFieldText, Required: false, Placeholder: "auto"},
			{Key: "forceSingleWriteFC16", Label: "单寄存器强制 FC16", Type: core.ConfigFieldBoolean, DefaultValue: false, Description: "兼容不支持 FC06 的从站，写单个保持寄存器时也使用 FC16 (0x10)"},
		},
		ConfigSchema: modbusGroupSchema(),
		TagSchema:    modbusTagSchema(),
	}
}

// NewRTUDriver 创建 RTU 驱动实例。
func NewRTUDriver(ctx context.Context, name string, cfg core.DriverConfig) (core.SouthDriver, error) {
	mc, err := parseRTUConfig(cfg.Config)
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
		openClient:     openRTUClient,
		stats:          map[string]int64{},
		compiledGroups: map[string]compiledModbusGroup{},
		reconnectDelay: reconnectDelay,
	}, nil
}

func openRTUClient(mc ModbusConfig) (busClient, error) {
	return modbuslib.NewRTUClient(modbuslib.RTUConfig{
		Port:       mc.SerialPort,
		Baud:       mc.Baud,
		DataBits:   mc.DataBits,
		Parity:     mc.Parity,
		StopBits:   mc.StopBits,
		Timeout:    mc.Timeout,
		FrameDelay: mc.FrameDelay,
	}), nil
}

func parseRTUConfig(m map[string]interface{}) (ModbusConfig, error) {
	if m == nil {
		return ModbusConfig{}, errors.New("modbus rtu: config is required")
	}
	port := strings.TrimSpace(configString(m, "serialPort"))
	if port == "" {
		return ModbusConfig{}, errors.New("modbus rtu: serialPort is required")
	}
	baud := configInt(m, "baud", 9600)
	if baud <= 0 {
		return ModbusConfig{}, errors.New("modbus rtu: baud must be positive")
	}
	dataBits := configInt(m, "dataBits", 8)
	if dataBits != 7 && dataBits != 8 {
		return ModbusConfig{}, fmt.Errorf("modbus rtu: dataBits %d is unsupported", dataBits)
	}
	parity := strings.ToLower(configString(m, "parity"))
	if parity == "" {
		parity = "none"
	}
	switch parity {
	case "none", "n", "even", "e", "odd", "o":
	default:
		return ModbusConfig{}, fmt.Errorf("modbus rtu: parity %q is unsupported", parity)
	}
	stopBits := configInt(m, "stopBits", 1)
	if stopBits != 1 && stopBits != 2 {
		return ModbusConfig{}, fmt.Errorf("modbus rtu: stopBits %d is unsupported", stopBits)
	}
	timeout := 3 * time.Second
	if raw, ok := m["timeout"]; ok {
		if parsed, good := parseDuration(raw); good {
			timeout = parsed
		}
	}
	var frameDelay time.Duration
	if raw, ok := m["frameDelay"]; ok && raw != nil {
		if s, isStr := raw.(string); isStr && strings.TrimSpace(s) == "" {
			frameDelay = 0
		} else {
			parsed, good := parseDuration(raw)
			if !good || parsed < 0 {
				return ModbusConfig{}, fmt.Errorf("modbus rtu: frameDelay %v is invalid", raw)
			}
			frameDelay = parsed
		}
	}
	unitID := byte(configInt(m, "unitId", 1))
	return ModbusConfig{
		SerialPort:           port,
		Baud:                 baud,
		DataBits:             dataBits,
		Parity:               parity,
		StopBits:             stopBits,
		Timeout:              timeout,
		FrameDelay:           frameDelay,
		UnitID:               unitID,
		ForceSingleWriteFC16: configBool(m, "forceSingleWriteFC16"),
	}, nil
}

func configBool(m map[string]interface{}, key string) bool {
	if m == nil {
		return false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	switch b := v.(type) {
	case bool:
		return b
	case string:
		s := strings.ToLower(strings.TrimSpace(b))
		return s == "true" || s == "1" || s == "yes"
	case int:
		return b != 0
	case int64:
		return b != 0
	case float64:
		return b != 0
	}
	return false
}

func configString(m map[string]interface{}, key string) string {
	value, ok := m[key]
	if !ok || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprintf("%v", value)
}

func configInt(m map[string]interface{}, key string, fallback int) int {
	value, ok := m[key]
	if !ok || value == nil {
		return fallback
	}
	switch n := value.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		var parsed int
		if _, err := fmt.Sscan(strings.TrimSpace(n), &parsed); err == nil {
			return parsed
		}
	}
	return fallback
}
