// Package logger 提供 zap 日志的全局初始化、轮转与同步。
package logger

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// Options defines logger output, format, and file rotation settings.
type Options struct {
	Level      string // debug / info / warn / error
	Output     string // stdout / stderr / file:/path/to/file
	Format     string // console (default) / json
	MaxSizeMB  int    // max size per log file in MiB (0 disables rotation)
	MaxBackups int    // max rotated files to retain (0 disables count pruning)
	MaxAgeDays int    // max age in days for rotated files (0 disables age pruning)
}

var (
	loggerMu     sync.Mutex
	globalLogger *zap.Logger
	activeCloser io.Closer
)

// Init 初始化全局 zap logger（兼容旧签名，默认 console 格式及 50MiB/5份/14天 轮转）。
func Init(level, output string) error {
	return InitWithOptions(Options{
		Level:      level,
		Output:     output,
		Format:     "console",
		MaxSizeMB:  50,
		MaxBackups: 5,
		MaxAgeDays: 14,
	})
}

// InitWithOptions 根据完整选项初始化全局 zap logger。
func InitWithOptions(opts Options) error {
	lvl := zapcore.InfoLevel
	if err := lvl.UnmarshalText([]byte(strings.ToLower(strings.TrimSpace(opts.Level)))); err != nil {
		lvl = zapcore.InfoLevel
	}

	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = "console"
	}
	if format != "console" && format != "json" {
		return fmt.Errorf("unsupported log format %q (want console or json)", opts.Format)
	}

	var (
		ws     zapcore.WriteSyncer
		closer io.Closer
		isFile bool
	)
	switch {
	case strings.HasPrefix(opts.Output, "file:"):
		isFile = true
		path := strings.TrimPrefix(opts.Output, "file:")
		maxBytes := int64(opts.MaxSizeMB) * 1024 * 1024
		if maxBytes < 0 {
			maxBytes = 0
		}
		rw, err := newRotatingFileWriter(path, maxBytes, opts.MaxBackups, opts.MaxAgeDays)
		if err != nil {
			return err
		}
		ws = rw
		closer = rw
	case opts.Output == "stderr":
		ws = zapcore.AddSync(os.Stderr)
	default:
		ws = zapcore.AddSync(os.Stdout)
	}

	encCfg := zap.NewProductionEncoderConfig()
	encCfg.TimeKey = "ts"
	encCfg.EncodeTime = zapcore.ISO8601TimeEncoder

	var encoder zapcore.Encoder
	switch {
	case format == "json":
		encCfg.EncodeLevel = zapcore.LowercaseLevelEncoder
		encoder = zapcore.NewJSONEncoder(encCfg)
	case isFile:
		// 文件输出不使用 ANSI 颜色转义符，避免日志查看与采集工具出现乱码。
		encCfg.EncodeLevel = zapcore.CapitalLevelEncoder
		encoder = zapcore.NewConsoleEncoder(encCfg)
	default:
		encCfg.EncodeLevel = zapcore.CapitalColorLevelEncoder
		encoder = zapcore.NewConsoleEncoder(encCfg)
	}

	core := zapcore.NewCore(encoder, ws, lvl)
	newLogger := zap.New(core, zap.AddCaller(), zap.AddStacktrace(zapcore.ErrorLevel))

	loggerMu.Lock()
	oldLogger := globalLogger
	oldCloser := activeCloser
	globalLogger = newLogger
	activeCloser = closer
	zap.ReplaceGlobals(newLogger)
	loggerMu.Unlock()

	if oldLogger != nil {
		_ = oldLogger.Sync()
	}
	if oldCloser != nil {
		_ = oldCloser.Close()
	}
	return nil
}

// Sync 刷新缓冲。
func Sync() {
	loggerMu.Lock()
	l := globalLogger
	loggerMu.Unlock()
	if l != nil {
		_ = l.Sync()
	}
}

// Close 关闭当前日志文件句柄（如果输出为文件）。
func Close() error {
	loggerMu.Lock()
	c := activeCloser
	activeCloser = nil
	loggerMu.Unlock()
	if c != nil {
		return c.Close()
	}
	return nil
}
