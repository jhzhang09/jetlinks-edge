package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

// Author: jhzhang
// Date: 2026-12-19

const auditPruneInterval = 10 * time.Minute

// InsertHistory 批量写入采样。不开启额外事务，避免和调用方已经持有的 SQLite 事务嵌套。
func (s *Store) InsertHistory(ctx context.Context, rows []core.HistorySample) error {
	if len(rows) == 0 {
		return nil
	}
	return s.db.WithContext(ctx).CreateInBatches(rows, 100).Error
}

// QueryHistory 按过滤条件返回采集组的历史采样，并还原 JSON 值。
func (s *Store) QueryHistory(ctx context.Context, filter core.HistoryFilter) ([]core.HistorySample, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	} else if limit > 2000 {
		limit = 2000
	}
	q := s.db.WithContext(ctx).Model(&core.HistorySample{})
	if gid := strings.TrimSpace(filter.GroupID); gid != "" {
		q = q.Where("group_id = ?", gid)
	}
	if tid := strings.TrimSpace(filter.TagID); tid != "" {
		q = q.Where("tag_id = ?", tid)
	}
	if name := strings.TrimSpace(filter.TagName); name != "" {
		q = q.Where("name = ?", name)
	}
	if qual := strings.ToLower(strings.TrimSpace(filter.Quality)); qual != "" {
		q = q.Where("quality = ?", qual)
	}
	if !filter.From.IsZero() {
		q = q.Where("sampled_at >= ?", filter.From)
	}
	if !filter.To.IsZero() {
		q = q.Where("sampled_at <= ?", filter.To)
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

// ListHistory 按采集组返回最近的采样，并还原 JSON 值。
func (s *Store) ListHistory(ctx context.Context, groupID string, since time.Time, limit int) ([]core.HistorySample, error) {
	return s.QueryHistory(ctx, core.HistoryFilter{
		GroupID: groupID,
		From:    since,
		Limit:   limit,
	})
}

// PruneHistory 删除保留期之前的采样。
func (s *Store) PruneHistory(ctx context.Context, before time.Time) error {
	if before.IsZero() {
		return nil
	}
	return s.db.WithContext(ctx).Where("sampled_at < ?", before).Delete(&core.HistorySample{}).Error
}

// SetAuditPolicy 设置操作审计的保留时长和最大行数（0 表示不限制对应维度）。
func (s *Store) SetAuditPolicy(retention time.Duration, maxRows int) {
	s.auditPruneMu.Lock()
	defer s.auditPruneMu.Unlock()
	if retention < 0 {
		retention = 0
	}
	if maxRows < 0 {
		maxRows = 0
	}
	s.auditRetention = retention
	s.auditMaxRows = maxRows
}

// PruneAudits 按时间和最大行数裁剪操作审计表。
func (s *Store) PruneAudits(ctx context.Context, before time.Time, maxRows int) error {
	if !before.IsZero() {
		if err := s.db.WithContext(ctx).Where("time < ?", before).Delete(&core.AuditEntry{}).Error; err != nil {
			return err
		}
	}
	if maxRows > 0 {
		var cutoff core.AuditEntry
		res := s.db.WithContext(ctx).Select("id").Order("id desc").Offset(maxRows).Limit(1).Find(&cutoff)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 && cutoff.ID > 0 {
			if err := s.db.WithContext(ctx).Where("id <= ?", cutoff.ID).Delete(&core.AuditEntry{}).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// InsertAudit 追加一条管理操作审计，并按间隔执行保留期和行数裁剪。
func (s *Store) InsertAudit(ctx context.Context, entry *core.AuditEntry) error {
	if entry == nil {
		return nil
	}
	if entry.Time.IsZero() {
		entry.Time = time.Now()
	}
	if err := s.db.WithContext(ctx).Create(entry).Error; err != nil {
		return err
	}

	now := time.Now()
	var (
		shouldPrune bool
		before      time.Time
		maxRows     int
	)
	s.auditPruneMu.Lock()
	if (s.auditRetention > 0 || s.auditMaxRows > 0) &&
		(s.lastAuditPrune.IsZero() || now.Sub(s.lastAuditPrune) >= auditPruneInterval) {
		s.lastAuditPrune = now
		shouldPrune = true
		if s.auditRetention > 0 {
			before = now.Add(-s.auditRetention)
		}
		maxRows = s.auditMaxRows
	}
	s.auditPruneMu.Unlock()

	if shouldPrune {
		if err := s.PruneAudits(ctx, before, maxRows); err != nil {
			zap.L().Warn("prune audit logs failed", zap.Error(err))
		}
	}
	return nil
}

// QueryAudits 按条件过滤并返回最近的管理操作审计。
func (s *Store) QueryAudits(ctx context.Context, filter core.AuditFilter) ([]core.AuditEntry, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	q := s.db.WithContext(ctx).Model(&core.AuditEntry{})
	if u := strings.TrimSpace(filter.Username); u != "" {
		q = q.Where("username LIKE ?", "%"+u+"%")
	}
	if m := strings.ToUpper(strings.TrimSpace(filter.Method)); m != "" {
		q = q.Where("method = ?", m)
	}
	if p := strings.TrimSpace(filter.Path); p != "" {
		q = q.Where("path LIKE ?", "%"+p+"%")
	}
	if filter.Status > 0 {
		q = q.Where("status = ?", filter.Status)
	}
	var rows []core.AuditEntry
	if err := q.Order("id desc").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// ListAudits 返回最近的管理操作审计。
func (s *Store) ListAudits(ctx context.Context, limit int) ([]core.AuditEntry, error) {
	return s.QueryAudits(ctx, core.AuditFilter{Limit: limit})
}
