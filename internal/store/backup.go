package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var (
	// ErrBackupUnsupported 表示当前存储驱动不支持 SQLite 在线快照备份。
	ErrBackupUnsupported = errors.New("online snapshot backup is only supported for sqlite storage")
	// ErrInvalidBackupName 表示备份文件名不符合安全白名单规则。
	ErrInvalidBackupName = errors.New("invalid backup filename")
	backupNameRe         = regexp.MustCompile(`^[a-zA-Z0-9._-]+\.db$`)
)

// BackupInfo 描述一个 SQLite 持久化快照文件。
type BackupInfo struct {
	Name      string    `json:"name"`
	SizeBytes int64     `json:"sizeBytes"`
	CreatedAt time.Time `json:"createdAt"`
}

// DriverName 返回当前存储引擎名称。
func (s *Store) DriverName() string {
	if s == nil {
		return ""
	}
	return s.driver
}

// IsSQLite 判断当前存储是否为 SQLite。
func (s *Store) IsSQLite() bool {
	if s == nil {
		return false
	}
	return s.driver == "sqlite" || s.driver == ""
}

// SetBackupDir 显式覆盖 SQLite 快照备份目录（主要用于测试或自定义路径）。
func (s *Store) SetBackupDir(dir string) {
	s.mu.Lock()
	s.backupDir = dir
	s.mu.Unlock()
}

func (s *Store) getBackupDir() (string, error) {
	s.mu.Lock()
	dir := s.backupDir
	s.mu.Unlock()
	if !s.IsSQLite() {
		return "", ErrBackupUnsupported
	}
	if dir == "" {
		return "", errors.New("sqlite backup directory is not configured")
	}
	return dir, nil
}

// CreateBackup 使用 SQLite 原生 `VACUUM INTO` 创建一致性在线快照，
// 随后执行 `PRAGMA quick_check` 校验完整性，并按 maxKeep 淘汰最旧备份。
func (s *Store) CreateBackup(ctx context.Context, maxKeep int) (*BackupInfo, error) {
	if maxKeep <= 0 {
		maxKeep = 10
	}
	dir, err := s.getBackupDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("create backup dir: %w", err)
	}

	now := time.Now().UTC()
	name := fmt.Sprintf("jetlinks-edge-%s.db", now.Format("20060102-150405"))
	destPath := filepath.Join(dir, name)
	if _, err := os.Stat(destPath); err == nil {
		name = fmt.Sprintf("jetlinks-edge-%s-%03d.db", now.Format("20060102-150405"), now.Nanosecond()/1e6)
		destPath = filepath.Join(dir, name)
	}

	if err := s.db.WithContext(ctx).Exec("VACUUM INTO ?", destPath).Error; err != nil {
		_ = os.Remove(destPath)
		return nil, fmt.Errorf("vacuum into backup failed: %w", err)
	}

	if err := verifySQLiteBackup(destPath); err != nil {
		_ = os.Remove(destPath)
		return nil, err
	}

	fi, err := os.Stat(destPath)
	if err != nil {
		return nil, err
	}
	s.pruneOldBackups(dir, maxKeep)
	return &BackupInfo{
		Name:      name,
		SizeBytes: fi.Size(),
		CreatedAt: fi.ModTime().UTC(),
	}, nil
}

func verifySQLiteBackup(path string) error {
	checkDB, err := gorm.Open(sqlite.Open(path), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return fmt.Errorf("open backup for verification: %w", err)
	}
	sqlDB, err := checkDB.DB()
	if err != nil {
		return fmt.Errorf("backup sql.DB: %w", err)
	}
	defer func() { _ = sqlDB.Close() }()

	var status string
	if err := checkDB.Raw("PRAGMA quick_check;").Scan(&status).Error; err != nil {
		return fmt.Errorf("backup quick_check failed: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(status), "ok") {
		return fmt.Errorf("backup integrity check failed: %s", status)
	}
	return nil
}

func (s *Store) pruneOldBackups(dir string, maxKeep int) {
	items, err := s.ListBackups()
	if err != nil || len(items) <= maxKeep {
		return
	}
	for _, old := range items[maxKeep:] {
		_ = os.Remove(filepath.Join(dir, old.Name))
	}
}

// ListBackups 按修改时间倒序返回所有快照备份文件。
func (s *Store) ListBackups() ([]BackupInfo, error) {
	if !s.IsSQLite() {
		return []BackupInfo{}, nil
	}
	dir, err := s.getBackupDir()
	if err != nil {
		return []BackupInfo{}, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []BackupInfo{}, nil
		}
		return nil, err
	}
	out := make([]BackupInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !backupNameRe.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, BackupInfo{
			Name:      e.Name(),
			SizeBytes: info.Size(),
			CreatedAt: info.ModTime().UTC(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// ResolveBackupPath 校验备份文件名并确保路径严格位于备份目录内。
func (s *Store) ResolveBackupPath(name string) (string, error) {
	dir, err := s.getBackupDir()
	if err != nil {
		return "", err
	}
	cleanName := strings.TrimSpace(name)
	if cleanName == "" || strings.ContainsAny(cleanName, `/\`) || strings.Contains(cleanName, "..") || !backupNameRe.MatchString(cleanName) {
		return "", ErrInvalidBackupName
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	absTarget, err := filepath.Abs(filepath.Join(absDir, cleanName))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absDir, absTarget)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", ErrInvalidBackupName
	}
	return absTarget, nil
}

// DeleteBackup 删除指定的备份文件。
func (s *Store) DeleteBackup(name string) error {
	path, err := s.ResolveBackupPath(name)
	if err != nil {
		return err
	}
	return os.Remove(path)
}
