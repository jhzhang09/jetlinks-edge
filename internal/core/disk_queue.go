package core

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/glebarez/sqlite"
)

// DiskQueueRecord 表示持久化磁盘队列中的一条待补发北向消息。
type DiskQueueRecord struct {
	ID        int64
	Message   NorthMessage
	SizeBytes int64
	CreatedAt time.Time
}

// DiskQueue 基于 SQLite WAL 模式为北向投递提供持久化的 Store-and-Forward 磁盘缓存队列。
// 当容量超过 maxBytes 时按 FIFO 淘汰最旧记录。
type DiskQueue struct {
	db       *sql.DB
	maxBytes int64
	mu       sync.Mutex
	closed   bool
}

// OpenDiskQueue 打开或创建 SQLite 磁盘队列文件。maxBytes <= 0 表示使用默认 128MB 上限。
func OpenDiskQueue(dbPath string, maxBytes int64) (*DiskQueue, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("disk queue path is required")
	}
	if maxBytes <= 0 {
		maxBytes = 128 * 1024 * 1024
	}
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." && !strings.HasPrefix(dbPath, ":memory:") && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(dir, 0750); err != nil {
			return nil, fmt.Errorf("mkdir disk queue dir: %w", err)
		}
	}

	db, err := sql.Open(sqlite.DriverName, dbPath)
	if err != nil {
		return nil, fmt.Errorf("open disk queue sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(0)

	for _, stmt := range []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA synchronous=NORMAL;",
		`CREATE TABLE IF NOT EXISTS queued_messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			payload BLOB NOT NULL,
			size_bytes INTEGER NOT NULL,
			created_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_queued_messages_id ON queued_messages(id);`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("init disk queue: %w", err)
		}
	}

	return &DiskQueue{
		db:       db,
		maxBytes: maxBytes,
	}, nil
}

// Enqueue 将一条北向消息写入磁盘队列；如总字节超出 maxBytes 则按 FIFO 淘汰最旧消息。
func (q *DiskQueue) Enqueue(msg NorthMessage) error {
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal disk queue message: %w", err)
	}
	size := int64(len(payload))
	if q.maxBytes > 0 && size > q.maxBytes {
		return fmt.Errorf("message size %d exceeds disk queue maxBytes %d", size, q.maxBytes)
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return errors.New("disk queue is closed")
	}

	tx, err := q.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if q.maxBytes > 0 {
		var totalBytes int64
		if err := tx.QueryRow(`SELECT COALESCE(SUM(size_bytes), 0) FROM queued_messages`).Scan(&totalBytes); err != nil {
			return err
		}
		if totalBytes+size > q.maxBytes {
			excess := (totalBytes + size) - q.maxBytes
			if err := evictOldestLocked(tx, excess); err != nil {
				return err
			}
		}
	}

	if _, err := tx.Exec(
		`INSERT INTO queued_messages (payload, size_bytes, created_at) VALUES (?, ?, ?)`,
		payload, size, time.Now().UnixMilli(),
	); err != nil {
		return err
	}
	return tx.Commit()
}

func evictOldestLocked(tx *sql.Tx, needFree int64) error {
	rows, err := tx.Query(`SELECT id, size_bytes FROM queued_messages ORDER BY id ASC`)
	if err != nil {
		return err
	}
	var ids []int64
	var freed int64
	for rows.Next() {
		var id, sz int64
		if err := rows.Scan(&id, &sz); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
		freed += sz
		if freed >= needFree {
			break
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if len(ids) == 0 {
		return nil
	}
	return deleteIDsLocked(tx, ids)
}

func deleteIDsLocked(execer interface {
	Exec(query string, args ...interface{}) (sql.Result, error)
}, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	placeholders := make([]string, len(ids))
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	query := fmt.Sprintf(`DELETE FROM queued_messages WHERE id IN (%s)`, strings.Join(placeholders, ","))
	_, err := execer.Exec(query, args...)
	return err
}

// PeekBatch 按写入顺序读取最多 limit 条待发送消息（读取不删除，需调用 Ack 确认删除）。
// 无法反序列化的行会在本次调用中删除，避免坏行占满 LIMIT 后让重放一直空转。
func (q *DiskQueue) PeekBatch(limit int) ([]DiskQueueRecord, error) {
	if limit <= 0 {
		limit = 32
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return nil, errors.New("disk queue is closed")
	}

	for {
		rows, err := q.db.Query(
			`SELECT id, payload, size_bytes, created_at FROM queued_messages ORDER BY id ASC LIMIT ?`,
			limit,
		)
		if err != nil {
			return nil, err
		}
		out, corrupt, scanned, scanErr := scanQueueRows(rows)
		_ = rows.Close()
		if scanErr != nil {
			return nil, scanErr
		}
		if len(corrupt) > 0 {
			if err := deleteIDsLocked(q.db, corrupt); err != nil {
				return nil, err
			}
		}
		if len(out) > 0 || scanned < limit {
			return out, nil
		}
	}
}

func scanQueueRows(rows *sql.Rows) (out []DiskQueueRecord, corrupt []int64, scanned int, err error) {
	for rows.Next() {
		var (
			id        int64
			raw       []byte
			sizeBytes int64
			createdMs int64
		)
		if err = rows.Scan(&id, &raw, &sizeBytes, &createdMs); err != nil {
			return nil, nil, scanned, err
		}
		scanned++
		var msg NorthMessage
		if unmarshalErr := json.Unmarshal(raw, &msg); unmarshalErr != nil {
			corrupt = append(corrupt, id)
			continue
		}
		out = append(out, DiskQueueRecord{
			ID:        id,
			Message:   msg,
			SizeBytes: sizeBytes,
			CreatedAt: time.UnixMilli(createdMs),
		})
	}
	return out, corrupt, scanned, rows.Err()
}

// Ack 在消息成功投递后从磁盘队列删除对应记录。
func (q *DiskQueue) Ack(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return errors.New("disk queue is closed")
	}
	return deleteIDsLocked(q.db, ids)
}

// DiskQueueSummary 描述持久化磁盘队列的概要统计与时间范围。
type DiskQueueSummary struct {
	Depth    int64
	Bytes    int64
	OldestAt *time.Time
	NewestAt *time.Time
}

// Summary 返回当前磁盘队列积压条数、总字节数及最旧/最新入队时间。
func (q *DiskQueue) Summary() DiskQueueSummary {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.db == nil {
		return DiskQueueSummary{}
	}
	var (
		sum      DiskQueueSummary
		oldestMs sql.NullInt64
		newestMs sql.NullInt64
	)
	_ = q.db.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(size_bytes), 0), MIN(created_at), MAX(created_at) FROM queued_messages`,
	).Scan(&sum.Depth, &sum.Bytes, &oldestMs, &newestMs)
	if oldestMs.Valid && oldestMs.Int64 > 0 {
		t := time.UnixMilli(oldestMs.Int64)
		sum.OldestAt = &t
	}
	if newestMs.Valid && newestMs.Int64 > 0 {
		t := time.UnixMilli(newestMs.Int64)
		sum.NewestAt = &t
	}
	return sum
}

// Clear 清空持久化磁盘队列并返回删除的消息条数。
func (q *DiskQueue) Clear() (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.db == nil {
		return 0, errors.New("disk queue is closed")
	}
	res, err := q.db.Exec(`DELETE FROM queued_messages`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// Stats 返回当前积压消息数和占用字节数。
func (q *DiskQueue) Stats() (depth int64, totalBytes int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.db == nil {
		return 0, 0
	}
	_ = q.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM queued_messages`).Scan(&depth, &totalBytes)
	return depth, totalBytes
}

// Depth 返回当前磁盘队列中的消息条数。
func (q *DiskQueue) Depth() int64 {
	d, _ := q.Stats()
	return d
}

// Bytes 返回当前磁盘队列占用的数据字节数。
func (q *DiskQueue) Bytes() int64 {
	_, b := q.Stats()
	return b
}

// Close 关闭底层 SQLite 连接。
func (q *DiskQueue) Close() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return nil
	}
	q.closed = true
	if q.db != nil {
		return q.db.Close()
	}
	return nil
}
