package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

var _ core.AlarmStore = (*Store)(nil)

// ListAlarms 按状态、严重级别与来源过滤分页查询告警历史。
func (s *Store) ListAlarms(ctx context.Context, filter core.AlarmFilter) ([]core.AlarmRecord, int64, error) {
	q := s.db.WithContext(ctx).Model(&core.AlarmRecord{})
	if status := strings.TrimSpace(filter.Status); status != "" {
		switch status {
		case "open":
			q = q.Where("status IN ?", []string{core.AlarmStatusActive, core.AlarmStatusAcknowledged})
		default:
			if strings.Contains(status, ",") {
				parts := strings.Split(status, ",")
				q = q.Where("status IN ?", parts)
			} else {
				q = q.Where("status = ?", status)
			}
		}
	}
	if sev := strings.TrimSpace(filter.Severity); sev != "" {
		q = q.Where("severity = ?", sev)
	}
	if src := strings.TrimSpace(filter.SourceType); src != "" {
		q = q.Where("source_type = ?", src)
	}

	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	var items []core.AlarmRecord
	if err := q.Order("last_seen_at desc, first_seen_at desc").Limit(limit).Offset(offset).Find(&items).Error; err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

// ListOpenDedupeKeys 返回全部未关闭且去重键非空的告警键，不截断条数。
func (s *Store) ListOpenDedupeKeys(ctx context.Context) ([]string, error) {
	var keys []string
	err := s.db.WithContext(ctx).Model(&core.AlarmRecord{}).
		Where("status IN ?", []string{core.AlarmStatusActive, core.AlarmStatusAcknowledged}).
		Where("dedupe_key <> ?", "").
		Distinct().
		Pluck("dedupe_key", &keys).Error
	return keys, err
}

// GetAlarm 按 ID 查询单条告警记录。
func (s *Store) GetAlarm(ctx context.Context, id string) (*core.AlarmRecord, error) {
	var rec core.AlarmRecord
	if err := s.db.WithContext(ctx).First(&rec, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &rec, nil
}

// UpsertActiveAlarm 对同一 dedupeKey 的未解决告警进行计数去重，否则新建一条活跃告警。
func (s *Store) UpsertActiveAlarm(ctx context.Context, rec *core.AlarmRecord) (*core.AlarmRecord, bool, error) {
	if rec == nil {
		return nil, false, errors.New("alarm record cannot be nil")
	}
	var out core.AlarmRecord
	var created bool
	now := time.Now()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing core.AlarmRecord
		if rec.DedupeKey != "" {
			err := tx.Where("dedupe_key = ? AND status IN ?", rec.DedupeKey, []string{core.AlarmStatusActive, core.AlarmStatusAcknowledged}).
				Order("last_seen_at desc").
				First(&existing).Error
			if err == nil {
				existing.Count++
				existing.LastSeenAt = now
				if rec.Severity != "" {
					existing.Severity = rec.Severity
				}
				if rec.Message != "" {
					existing.Message = rec.Message
				}
				if rec.Details != nil {
					existing.Details = rec.Details
				}
				if err := tx.Save(&existing).Error; err != nil {
					return err
				}
				out = existing
				created = false
				return nil
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}

		cp := *rec
		if cp.ID == "" {
			cp.ID = uuid.NewString()
		}
		if cp.Severity == "" {
			cp.Severity = core.AlarmSeverityWarning
		}
		cp.Status = core.AlarmStatusActive
		if cp.Count <= 0 {
			cp.Count = 1
		}
		if cp.FirstSeenAt.IsZero() {
			cp.FirstSeenAt = now
		}
		cp.LastSeenAt = now
		if err := tx.Create(&cp).Error; err != nil {
			return err
		}
		out = cp
		created = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return &out, created, nil
}

// ResolveAlarmByKey 关闭指定去重键下处于活跃或已确认状态的告警。
func (s *Store) ResolveAlarmByKey(ctx context.Context, dedupeKey string) (*core.AlarmRecord, error) {
	if dedupeKey == "" {
		return nil, nil
	}
	var resolved *core.AlarmRecord
	now := time.Now()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var open []core.AlarmRecord
		if err := tx.Where("dedupe_key = ? AND status IN ?", dedupeKey, []string{core.AlarmStatusActive, core.AlarmStatusAcknowledged}).
			Find(&open).Error; err != nil {
			return err
		}
		if len(open) == 0 {
			return nil
		}
		if err := tx.Model(&core.AlarmRecord{}).
			Where("dedupe_key = ? AND status IN ?", dedupeKey, []string{core.AlarmStatusActive, core.AlarmStatusAcknowledged}).
			Updates(map[string]interface{}{
				"status":      core.AlarmStatusResolved,
				"resolved_at": now,
			}).Error; err != nil {
			return err
		}
		open[0].Status = core.AlarmStatusResolved
		open[0].ResolvedAt = &now
		resolved = &open[0]
		return nil
	})
	return resolved, err
}

// AckAlarm 确认一条告警。
func (s *Store) AckAlarm(ctx context.Context, id, user string) (*core.AlarmRecord, error) {
	var rec core.AlarmRecord
	now := time.Now()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&rec, "id = ?", id).Error; err != nil {
			return err
		}
		if rec.Status == core.AlarmStatusResolved {
			return nil
		}
		rec.Status = core.AlarmStatusAcknowledged
		rec.AckedAt = &now
		rec.AckedBy = user
		return tx.Save(&rec).Error
	})
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &rec, nil
}

// ResolveAlarm 手动将告警标记为已解决。
func (s *Store) ResolveAlarm(ctx context.Context, id string) (*core.AlarmRecord, error) {
	var rec core.AlarmRecord
	now := time.Now()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&rec, "id = ?", id).Error; err != nil {
			return err
		}
		rec.Status = core.AlarmStatusResolved
		rec.ResolvedAt = &now
		return tx.Save(&rec).Error
	})
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &rec, nil
}

// PruneAlarms 清理早于给定时间的已解决历史告警。
func (s *Store) PruneAlarms(ctx context.Context, before time.Time) (int64, error) {
	res := s.db.WithContext(ctx).
		Where("status = ? AND last_seen_at < ?", core.AlarmStatusResolved, before).
		Delete(&core.AlarmRecord{})
	return res.RowsAffected, res.Error
}
