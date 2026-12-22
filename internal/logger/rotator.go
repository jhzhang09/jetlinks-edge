package logger

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type rotatingFileWriter struct {
	mu         sync.Mutex
	path       string
	dir        string
	stem       string
	ext        string
	maxBytes   int64
	maxBackups int
	maxAgeDays int
	file       *os.File
	size       int64
	now        func() time.Time
}

func newRotatingFileWriter(path string, maxBytes int64, maxBackups, maxAgeDays int) (*rotatingFileWriter, error) {
	cleanPath := filepath.Clean(path)
	dir := filepath.Dir(cleanPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create log dir: %w", err)
	}
	base := filepath.Base(cleanPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	w := &rotatingFileWriter{
		path:       cleanPath,
		dir:        dir,
		stem:       stem,
		ext:        ext,
		maxBytes:   maxBytes,
		maxBackups: maxBackups,
		maxAgeDays: maxAgeDays,
		now:        time.Now,
	}
	if err := w.openFile(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *rotatingFileWriter) openFile() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644) // #nosec G302,G304 -- user-configured log path
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("stat log file: %w", err)
	}
	w.file = f
	w.size = info.Size()
	return nil
}

func (w *rotatingFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.file == nil {
		if err := w.openFile(); err != nil {
			return 0, err
		}
	}
	if w.maxBytes > 0 && w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingFileWriter) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Sync()
		_ = w.file.Close()
		w.file = nil
	}
	backupPath := w.nextBackupPathLocked()
	if err := os.Rename(w.path, backupPath); err != nil && !os.IsNotExist(err) {
		_ = w.openFile()
		return fmt.Errorf("rotate log file: %w", err)
	}
	if err := w.openFile(); err != nil {
		return err
	}
	w.cleanupLocked()
	return nil
}

func (w *rotatingFileWriter) nextBackupPathLocked() string {
	stamp := w.now().Format("20060102-150405.000")
	candidate := filepath.Join(w.dir, fmt.Sprintf("%s-%s%s", w.stem, stamp, w.ext))
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	for i := 1; ; i++ {
		candidate = filepath.Join(w.dir, fmt.Sprintf("%s-%s-%d%s", w.stem, stamp, i, w.ext))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
}

func (w *rotatingFileWriter) cleanupLocked() {
	if w.maxBackups <= 0 && w.maxAgeDays <= 0 {
		return
	}
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return
	}
	prefix := w.stem + "-"
	type backupItem struct {
		path    string
		modTime time.Time
	}
	var backups []backupItem
	cutoff := w.now().Add(-time.Duration(w.maxAgeDays) * 24 * time.Hour)

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, w.ext) {
			continue
		}
		fullPath := filepath.Join(w.dir, name)
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if w.maxAgeDays > 0 && info.ModTime().Before(cutoff) {
			_ = os.Remove(fullPath)
			continue
		}
		backups = append(backups, backupItem{path: fullPath, modTime: info.ModTime()})
	}

	if w.maxBackups <= 0 || len(backups) <= w.maxBackups {
		return
	}
	sort.Slice(backups, func(i, j int) bool {
		if !backups[i].modTime.Equal(backups[j].modTime) {
			return backups[i].modTime.After(backups[j].modTime)
		}
		return backups[i].path > backups[j].path
	})
	for _, old := range backups[w.maxBackups:] {
		_ = os.Remove(old.path)
	}
}

func (w *rotatingFileWriter) Sync() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	return w.file.Sync()
}

func (w *rotatingFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}
