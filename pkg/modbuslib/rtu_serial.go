package modbuslib

import (
	"fmt"
	"strings"
	"time"

	goserial "go.bug.st/serial"
)

// openSerialPort 按 RTU 参数打开系统串口。调用方负责关闭。
func openSerialPort(cfg RTUConfig) (serialReadWriter, error) {
	path := strings.TrimSpace(cfg.Port)
	if path == "" {
		return nil, fmt.Errorf("modbus rtu: serial port is required")
	}
	baud := cfg.Baud
	if baud <= 0 {
		baud = 9600
	}
	dataBits := cfg.DataBits
	if dataBits == 0 {
		dataBits = 8
	}
	parity := goserial.NoParity
	switch strings.ToLower(strings.TrimSpace(cfg.Parity)) {
	case "", "none", "n":
		parity = goserial.NoParity
	case "even", "e":
		parity = goserial.EvenParity
	case "odd", "o":
		parity = goserial.OddParity
	default:
		return nil, fmt.Errorf("modbus rtu: unsupported parity %q", cfg.Parity)
	}
	stopBits := goserial.OneStopBit
	switch cfg.StopBits {
	case 0, 1:
		stopBits = goserial.OneStopBit
	case 2:
		stopBits = goserial.TwoStopBits
	default:
		return nil, fmt.Errorf("modbus rtu: unsupported stop bits %d", cfg.StopBits)
	}
	port, err := goserial.Open(path, &goserial.Mode{
		BaudRate: baud,
		DataBits: dataBits,
		Parity:   parity,
		StopBits: stopBits,
	})
	if err != nil {
		return nil, fmt.Errorf("modbus rtu open %s: %w", path, err)
	}
	_ = port.SetReadTimeout(cfg.Timeout)
	if cfg.Timeout <= 0 {
		_ = port.SetReadTimeout(3 * time.Second)
	}
	return port, nil
}
