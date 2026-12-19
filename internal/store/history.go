package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

// Author: jhzhang
// Date: 2026-12-19

// InsertHistory 批量写入采样。不开启额外事务，避免和调用方已经持有的 SQLite 事务嵌套。
func (s *Store) InsertHistory(ctx context.Context, rows []core.HistorySample) error {
	if len(rows) == 0 {
		return nil
	}
	return s.db.WithContext(ctx).CreateInBatches(rows, 100).Error
}

// ListHistory 按采集组返回最近的采样，并还原 JSON 值。
func (s *Store) ListHistory(ctx context.Context, groupID string, since time.Time, limit int) ([]core.HistorySample, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	q := s.db.WithContext(ctx).Where("group_id = ?", groupID)
	if !since.IsZero() {
		q = q.Where("sampled_at >= ?", since)
	}
	var rows []core.HistorySample
	if err := q.Order("sampled_at desc").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].ValueJSON == "" {
			continue
		}
		var value any
		if err := json.Unmarshal([]byte(rows[i].ValueJSON), &value); err == nil {
			rows[i].Value = value
		}
	}
	return rows, nil
}

// PruneHistory 删除保留期之前的采样。
func (s *Store) PruneHistory(ctx context.Context, before time.Time) error {
	if before.IsZero() {
		return nil
	}
	return s.db.WithContext(ctx).Where("sampled_at < ?", before).Delete(&core.HistorySample{}).Error
}

// InsertAudit 追加一条管理操作审计。
func (s *Store) InsertAudit(ctx context.Context, entry *core.AuditEntry) error {
	if entry == nil {
		return nil
	}
	if entry.Time.IsZero() {
		entry.Time = time.Now()
	}
	return s.db.WithContext(ctx).Create(entry).Error
}

// ListAudits 返回最近的管理操作审计。
func (s *Store) ListAudits(ctx context.Context, limit int) ([]core.AuditEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var rows []core.AuditEntry
	if err := s.db.WithContext(ctx).Order("id desc").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}
