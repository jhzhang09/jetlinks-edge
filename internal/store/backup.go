package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var (
	// ErrBackupUnsupported 表示当前存储驱动不支持 SQLite 在线快照备份。
	ErrBackupUnsupported = errors.New("online snapshot backup is only supported for sqlite storage")
	// ErrInvalidBackupName 表示备份文件名不符合安全白名单规则。
	ErrInvalidBackupName = errors.New("invalid backup filename")
	// ErrBackupTooLarge 表示上传的快照文件超出大小限制。
	ErrBackupTooLarge = errors.New("backup file exceeds maximum allowed size")
	// ErrInvalidBackupFile 表示快照文件不是有效的 JetLinks Edge SQLite 数据库。
	ErrInvalidBackupFile = errors.New("invalid sqlite backup file")

	backupNameRe    = regexp.MustCompile(`^[a-zA-Z0-9._-]+\.db$`)
	sqlIdentRe      = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	sqliteMagic     = []byte("SQLite format 3\x00")
	coreTableChecks = []string{"users", "connections", "groups", "north_apps"}
)

const defaultBackupMaxKeep = 10

// BackupInfo 描述一个 SQLite 持久化快照文件。
type BackupInfo struct {
	Name      string    `json:"name"`
	SizeBytes int64     `json:"sizeBytes"`
	CreatedAt time.Time `json:"createdAt"`
}

// BackupStatus 描述当前存储备份策略与运行时统计。
type BackupStatus struct {
	Supported         bool       `json:"supported"`
	Driver            string     `json:"driver"`
	BackupIntervalSec int64      `json:"backupIntervalSec"`
	MaxKeep           int        `json:"maxKeep"`
	CreatedTotal      uint64     `json:"createdTotal"`
	LastBackupAt      *time.Time `json:"lastBackupAt,omitempty"`
}

// RestoreResult 描述一次在线快照恢复的结果。
type RestoreResult struct {
	RestoredFrom     string `json:"restoredFrom"`
	PreRestoreBackup string `json:"preRestoreBackup"`
	TablesRestored   int    `json:"tablesRestored"`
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

// SetBackupPolicy 设置 SQLite 自动备份间隔与最多保留份数。
func (s *Store) SetBackupPolicy(interval time.Duration, maxKeep int) {
	if maxKeep <= 0 {
		maxKeep = defaultBackupMaxKeep
	}
	s.mu.Lock()
	s.backupInterval = interval
	s.backupMaxKeep = maxKeep
	s.mu.Unlock()
}

// BackupStatus 返回当前备份策略、累计次数与最近一次备份时间。
func (s *Store) BackupStatus() BackupStatus {
	s.mu.Lock()
	interval := s.backupInterval
	maxKeep := s.backupMaxKeep
	s.mu.Unlock()
	if maxKeep <= 0 {
		maxKeep = defaultBackupMaxKeep
	}
	status := BackupStatus{
		Supported:         s.IsSQLite(),
		Driver:            s.DriverName(),
		BackupIntervalSec: int64(interval / time.Second),
		MaxKeep:           maxKeep,
		CreatedTotal:      s.backupCreated.Load(),
	}
	if ts := s.lastBackupUnix.Load(); ts > 0 {
		t := time.Unix(ts, 0).UTC()
		status.LastBackupAt = &t
	} else if s.IsSQLite() {
		if items, err := s.ListBackups(); err == nil && len(items) > 0 {
			t := items[0].CreatedAt.UTC()
			status.LastBackupAt = &t
		}
	}
	return status
}

// StartBackupScheduler 按配置的 backupInterval 启动后台定时 SQLite 快照任务。
// 返回的 stop 函数会取消任务并等待协程退出。
func (s *Store) StartBackupScheduler(ctx context.Context) func() {
	if !s.IsSQLite() {
		return func() {}
	}
	s.mu.Lock()
	interval := s.backupInterval
	maxKeep := s.backupMaxKeep
	s.mu.Unlock()
	if interval <= 0 {
		return func() {}
	}
	if maxKeep <= 0 {
		maxKeep = defaultBackupMaxKeep
	}

	schedCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-schedCtx.Done():
				return
			case <-ticker.C:
				bCtx, bCancel := context.WithTimeout(schedCtx, 30*time.Second)
				info, err := s.CreateBackup(bCtx, maxKeep)
				bCancel()
				if err != nil {
					if schedCtx.Err() != nil {
						return
					}
					zap.L().Warn("scheduled sqlite backup failed", zap.Error(err))
					continue
				}
				zap.L().Info("scheduled sqlite backup completed",
					zap.String("name", info.Name),
					zap.Int64("sizeBytes", info.SizeBytes))
			}
		}
	}()
	return func() {
		cancel()
		wg.Wait()
	}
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
// 随后执行 `PRAGMA quick_check` 与核心表校验，并按 maxKeep 淘汰最旧备份。
func (s *Store) CreateBackup(ctx context.Context, maxKeep int) (*BackupInfo, error) {
	if maxKeep <= 0 {
		s.mu.Lock()
		maxKeep = s.backupMaxKeep
		s.mu.Unlock()
		if maxKeep <= 0 {
			maxKeep = defaultBackupMaxKeep
		}
	}
	return s.CreateNamedBackup(ctx, "jetlinks-edge", maxKeep)
}

// CreateNamedBackup 创建指定前缀的 SQLite 在线快照；maxKeep <= 0 时不触发淘汰（用于 pre-restore 保护点）。
func (s *Store) CreateNamedBackup(ctx context.Context, prefix string, maxKeep int) (*BackupInfo, error) {
	prefix = sanitizeBackupBase(prefix)
	dir, err := s.getBackupDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("create backup dir: %w", err)
	}

	now := time.Now().UTC()
	name := fmt.Sprintf("%s-%s.db", prefix, now.Format("20060102-150405"))
	destPath := filepath.Join(dir, name)
	if _, err := os.Stat(destPath); err == nil {
		name = fmt.Sprintf("%s-%s-%03d.db", prefix, now.Format("20060102-150405"), now.Nanosecond()/1e6)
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
	if maxKeep > 0 {
		s.pruneOldBackups(dir, maxKeep)
	}
	s.backupCreated.Add(1)
	s.lastBackupUnix.Store(fi.ModTime().UTC().Unix())
	return &BackupInfo{
		Name:      name,
		SizeBytes: fi.Size(),
		CreatedAt: fi.ModTime().UTC(),
	}, nil
}

// SaveUploadedBackup 校验并保存上传的 SQLite 快照文件。
func (s *Store) SaveUploadedBackup(r io.Reader, origName string, maxBytes int64) (*BackupInfo, error) {
	if maxBytes <= 0 {
		maxBytes = 128 << 20
	}
	dir, err := s.getBackupDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("create backup dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".upload-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("create temp backup file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	written, err := io.Copy(tmp, io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read uploaded backup: %w", err)
	}
	if written > maxBytes {
		return nil, ErrBackupTooLarge
	}
	if written < int64(len(sqliteMagic)) {
		return nil, fmt.Errorf("%w: file is too small", ErrInvalidBackupFile)
	}
	if err := tmp.Sync(); err != nil {
		return nil, fmt.Errorf("sync uploaded backup: %w", err)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek uploaded backup: %w", err)
	}
	var hdr [16]byte
	if _, err := io.ReadFull(tmp, hdr[:]); err != nil {
		return nil, fmt.Errorf("%w: read header: %v", ErrInvalidBackupFile, err)
	}
	if !bytes.Equal(hdr[:], sqliteMagic) {
		return nil, fmt.Errorf("%w: missing sqlite magic header", ErrInvalidBackupFile)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("close uploaded backup: %w", err)
	}

	if err := verifySQLiteBackup(tmpPath); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidBackupFile, err)
	}

	base := sanitizeBackupBase(strings.TrimSuffix(filepath.Base(origName), filepath.Ext(origName)))
	now := time.Now().UTC()
	name := fmt.Sprintf("uploaded-%s-%s.db", now.Format("20060102-150405"), base)
	destPath := filepath.Join(dir, name)
	if _, err := os.Stat(destPath); err == nil {
		name = fmt.Sprintf("uploaded-%s-%03d-%s.db", now.Format("20060102-150405"), now.Nanosecond()/1e6, base)
		destPath = filepath.Join(dir, name)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return nil, fmt.Errorf("commit uploaded backup: %w", err)
	}
	cleanup = false

	fi, err := os.Stat(destPath)
	if err != nil {
		return nil, err
	}
	s.lastBackupUnix.Store(fi.ModTime().UTC().Unix())
	return &BackupInfo{
		Name:      name,
		SizeBytes: fi.Size(),
		CreatedAt: fi.ModTime().UTC(),
	}, nil
}

// RestoreFromBackup 将指定快照原子恢复到当前 SQLite 数据库中：
// 1. 校验目标快照完整性与核心表结构；
// 2. 先自动生成 pre-restore-*.db 保护点（不触发淘汰）；
// 3. 在单连接事务内 ATTACH 快照并覆盖公共表数据；
// 4. 释放连接后重新执行 AutoMigrate 保证 schema 最新。
func (s *Store) RestoreFromBackup(ctx context.Context, name string) (*RestoreResult, error) {
	srcPath, err := s.ResolveBackupPath(name)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(srcPath); err != nil {
		return nil, err
	}
	if err := verifySQLiteBackup(srcPath); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidBackupFile, err)
	}

	// 注意：必须在获取 pinned *sql.Conn 之前完成保护点快照，避免 MaxOpenConns(1) 死锁。
	pre, err := s.CreateNamedBackup(ctx, "pre-restore", 0)
	if err != nil {
		return nil, fmt.Errorf("create pre-restore safety backup: %w", err)
	}

	restoredCount, err := s.copyFromSQLiteBackup(ctx, srcPath)
	if err != nil {
		return nil, err
	}
	if err := s.Migrate(); err != nil {
		return nil, fmt.Errorf("post-restore migrate failed: %w", err)
	}
	return &RestoreResult{
		RestoredFrom:     name,
		PreRestoreBackup: pre.Name,
		TablesRestored:   restoredCount,
	}, nil
}

func (s *Store) copyFromSQLiteBackup(ctx context.Context, srcPath string) (int, error) {
	sqlDB, err := s.db.DB()
	if err != nil {
		return 0, err
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf("acquire sqlite conn for restore: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, "ATTACH DATABASE ? AS restore_src", srcPath); err != nil {
		return 0, fmt.Errorf("attach backup db failed: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "DETACH DATABASE restore_src")
	}()

	mainTables, err := listSQLiteTables(ctx, conn, "main")
	if err != nil {
		return 0, fmt.Errorf("list main tables: %w", err)
	}
	srcTables, err := listSQLiteTables(ctx, conn, "restore_src")
	if err != nil {
		return 0, fmt.Errorf("list backup tables: %w", err)
	}

	srcSet := make(map[string]struct{}, len(srcTables))
	for _, t := range srcTables {
		srcSet[t] = struct{}{}
	}
	var commonTables []string
	for _, t := range mainTables {
		if !sqlIdentRe.MatchString(t) {
			continue
		}
		if _, ok := srcSet[t]; ok {
			commonTables = append(commonTables, t)
		}
	}
	if len(commonTables) == 0 {
		return 0, fmt.Errorf("%w: no matching tables found", ErrInvalidBackupFile)
	}

	type tablePlan struct {
		name string
		cols []string
	}
	plans := make([]tablePlan, 0, len(commonTables))
	for _, tbl := range commonTables {
		mainCols, err := listSQLiteColumns(ctx, conn, "main", tbl)
		if err != nil {
			return 0, fmt.Errorf("inspect main table %s: %w", tbl, err)
		}
		srcCols, err := listSQLiteColumns(ctx, conn, "restore_src", tbl)
		if err != nil {
			return 0, fmt.Errorf("inspect backup table %s: %w", tbl, err)
		}
		srcColSet := make(map[string]struct{}, len(srcCols))
		for _, c := range srcCols {
			srcColSet[c] = struct{}{}
		}
		var cols []string
		for _, c := range mainCols {
			if !sqlIdentRe.MatchString(c) {
				continue
			}
			if _, ok := srcColSet[c]; ok {
				cols = append(cols, `"`+c+`"`)
			}
		}
		if len(cols) > 0 {
			plans = append(plans, tablePlan{name: tbl, cols: cols})
		}
	}

	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
		return 0, fmt.Errorf("disable foreign_keys: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "PRAGMA foreign_keys = ON;")
	}()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE;"); err != nil {
		return 0, fmt.Errorf("begin restore tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK;")
		}
	}()

	for _, p := range plans {
		quotedTbl := `"` + p.name + `"`
		if _, err := conn.ExecContext(ctx, "DELETE FROM main."+quotedTbl); err != nil {
			return 0, fmt.Errorf("clear table %s: %w", p.name, err)
		}
		colList := strings.Join(p.cols, ", ")
		query := fmt.Sprintf("INSERT INTO main.%s (%s) SELECT %s FROM restore_src.%s", quotedTbl, colList, colList, quotedTbl)
		if _, err := conn.ExecContext(ctx, query); err != nil {
			return 0, fmt.Errorf("restore table %s: %w", p.name, err)
		}
	}

	if _, err := conn.ExecContext(ctx, "COMMIT;"); err != nil {
		return 0, fmt.Errorf("commit restore tx: %w", err)
	}
	committed = true
	return len(plans), nil
}

// RestoreSQLiteFile 离线将备份文件恢复到目标 SQLite DSN 文件，
// 若目标文件已存在则先备份到 <dir>/backups/pre-restore-*.db。
func RestoreSQLiteFile(targetDSN, backupPath string) (string, error) {
	if targetDSN == "" || strings.HasPrefix(targetDSN, ":memory:") || strings.HasPrefix(targetDSN, "file:") {
		return "", errors.New("offline restore requires a file-based sqlite DSN")
	}
	if err := verifySQLiteBackup(backupPath); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidBackupFile, err)
	}
	targetDir := filepath.Dir(targetDSN)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", fmt.Errorf("create target dir: %w", err)
	}

	preBackupPath := ""
	if _, err := os.Stat(targetDSN); err == nil {
		backupsDir := filepath.Join(targetDir, "backups")
		if err := os.MkdirAll(backupsDir, 0o750); err != nil {
			return "", fmt.Errorf("create backups dir: %w", err)
		}
		now := time.Now().UTC()
		preBackupPath = filepath.Join(backupsDir, fmt.Sprintf("pre-restore-%s.db", now.Format("20060102-150405")))
		if err := copyFileSync(targetDSN, preBackupPath, 0o640); err != nil {
			return "", fmt.Errorf("create pre-restore copy: %w", err)
		}
	}

	tmp, err := os.CreateTemp(targetDir, ".restore-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temp restore file: %w", err)
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := copyFileSync(backupPath, tmpPath, 0o640); err != nil {
		return "", fmt.Errorf("copy backup to temp file: %w", err)
	}
	_ = os.Remove(targetDSN + "-wal")
	_ = os.Remove(targetDSN + "-shm")
	if err := os.Rename(tmpPath, targetDSN); err != nil {
		return "", fmt.Errorf("replace sqlite database file: %w", err)
	}
	cleanup = false
	return preBackupPath, nil
}

func copyFileSync(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func listSQLiteTables(ctx context.Context, conn *sql.Conn, schema string) ([]string, error) {
	rows, err := conn.QueryContext(ctx, fmt.Sprintf("SELECT name FROM %s.sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%%' ORDER BY name", schema))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func listSQLiteColumns(ctx context.Context, conn *sql.Conn, schema, table string) ([]string, error) {
	rows, err := conn.QueryContext(ctx, fmt.Sprintf(`PRAGMA %s.table_info("%s")`, schema, table))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var cols []string
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func sanitizeBackupBase(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
			if b.Len() >= 32 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return "snapshot"
	}
	return b.String()
}

func verifySQLiteBackup(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open backup for verification: %w", err)
	}
	var hdr [16]byte
	_, hdrErr := io.ReadFull(f, hdr[:])
	_ = f.Close()
	if hdrErr != nil || !bytes.Equal(hdr[:], sqliteMagic) {
		return fmt.Errorf("invalid sqlite header")
	}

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

	var count int64
	if err := checkDB.Raw(
		"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN (?, ?, ?, ?)",
		coreTableChecks[0], coreTableChecks[1], coreTableChecks[2], coreTableChecks[3],
	).Scan(&count).Error; err != nil {
		return fmt.Errorf("inspect backup schema failed: %w", err)
	}
	if count == 0 {
		return errors.New("backup does not contain JetLinks Edge schema tables")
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
