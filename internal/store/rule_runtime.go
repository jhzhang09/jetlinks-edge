package store

import (
	"context"
	"errors"
	"time"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

// Author: jhzhang
// Date: 2026-12-19

// ListRuleRuntimes 返回全部已落库的规则运行态。
func (s *Store) ListRuleRuntimes(ctx context.Context) ([]core.RuleRuntimeRecord, error) {
	var rows []core.RuleRuntimeRecord
	if err := s.db.WithContext(ctx).Order("updated_at asc").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// SaveRuleRuntime 覆盖一条规则运行态。调用方传入完整字段，避免零值被漏写。
func (s *Store) SaveRuleRuntime(ctx context.Context, rec *core.RuleRuntimeRecord) error {
	if rec == nil || rec.Key == "" {
		return errors.New("rule runtime key is required")
	}
	rec.UpdatedAt = time.Now()
	return s.db.WithContext(ctx).Save(rec).Error
}

// DeleteRuleRuntime 删除一条已经不再持续的运行态。
func (s *Store) DeleteRuleRuntime(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	return s.db.WithContext(ctx).Delete(&core.RuleRuntimeRecord{}, "key = ?", key).Error
}
