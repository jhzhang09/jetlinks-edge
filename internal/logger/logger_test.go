// Package logger 测试全局日志初始化、格式、去色与轮转。
// @author jhzhang
// @date 2026-06-13
package logger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestInit(t *testing.T) {
	// 1. 测试 stdout 初始化
	if err := Init("debug", "stdout"); err != nil {
		t.Fatalf("Init with stdout failed: %v", err)
	}
	Sync()

	// 2. 测试 stderr 初始化
	if err := Init("warn", "stderr"); err != nil {
		t.Fatalf("Init with stderr failed: %v", err)
	}
	Sync()

	// 3. 测试 invalid level (应默认回退到 info)
	if err := Init("invalid-level-name", "stdout"); err != nil {
		t.Fatalf("Init with invalid level failed: %v", err)
	}
	Sync()

	// 4. 测试文件输出初始化（不应包含 ANSI 颜色转义符）
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "nested", "test-edge.log")
	if err := Init("info", "file:"+logPath); err != nil {
		t.Fatalf("Init with file output failed: %v", err)
	}
	zap.L().Info("hello file log")
	Sync()
	if err := Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("expected log file at %s: %v", logPath, err)
	}
	content := string(raw)
	if !strings.Contains(content, "hello file log") {
		t.Fatalf("log file missing message: %q", content)
	}
	if strings.Contains(content, "\x1b[") {
		t.Fatalf("file log should not contain ANSI color escapes: %q", content)
	}
}

func TestInitWithOptionsJSONAndValidation(t *testing.T) {
	if err := InitWithOptions(Options{Level: "info", Output: "stdout", Format: "yaml"}); err == nil {
		t.Fatal("expected unsupported log format to fail")
	}

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "edge.json.log")
	if err := InitWithOptions(Options{
		Level:      "info",
		Output:     "file:" + logPath,
		Format:     "json",
		MaxSizeMB:  1,
		MaxBackups: 2,
		MaxAgeDays: 7,
	}); err != nil {
		t.Fatalf("InitWithOptions json failed: %v", err)
	}
	zap.L().Info("structured entry", zap.String("component", "test"))
	Sync()
	if err := Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]interface{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &obj); err != nil {
		t.Fatalf("expected valid JSON log line, got %q: %v", string(raw), err)
	}
	if obj["msg"] != "structured entry" || obj["level"] != "info" || obj["component"] != "test" {
		t.Fatalf("unexpected JSON log object: %+v", obj)
	}
}

func TestRotatingFileWriterRotatesAndPrunes(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "app.log")
	stalePath := filepath.Join(tmpDir, "app-20200101-000000.000.log")
	if err := os.WriteFile(stalePath, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(stalePath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	rw, err := newRotatingFileWriter(logPath, 60, 2, 14)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rw.Close() }()

	// Write enough lines to trigger several rotations.
	line := strings.Repeat("a", 29) + "\n"
	for range 8 {
		if _, err := rw.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}

	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("expected stale backup %s to be pruned by age", stalePath)
	}

	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	var backups int
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "app-") && strings.HasSuffix(entry.Name(), ".log") {
			backups++
		}
	}
	if backups > 2 {
		t.Fatalf("expected at most 2 rotated backups, got %d", backups)
	}
	if backups == 0 {
		t.Fatal("expected at least 1 rotated backup")
	}
}
