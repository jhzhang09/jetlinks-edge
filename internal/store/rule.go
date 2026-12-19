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

var _ core.RuleStore = (*Store)(nil)

// ListRules 列出全部本地边缘规则。
func (s *Store) ListRules(ctx context.Context) ([]core.EdgeRule, error) {
	var list []core.EdgeRule
	if err := s.db.WithContext(ctx).Order("created_at asc, name asc").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// GetRule 按 ID 查询单条边缘规则。
func (s *Store) GetRule(ctx context.Context, id string) (*core.EdgeRule, error) {
	var r core.EdgeRule
	if err := s.db.WithContext(ctx).First(&r, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &r, nil
}

// SaveRule 新增或更新边缘规则（确保显式 False 启用状态不被 gorm default 标签覆盖）。
func (s *Store) SaveRule(ctx context.Context, r *core.EdgeRule) error {
	if r == nil {
		return errors.New("rule cannot be nil")
	}
	r.Name = strings.TrimSpace(r.Name)
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	if r.Logic == "" {
		r.Logic = "and"
	}
	if r.Conditions == nil {
		r.Conditions = []core.RuleCondition{}
	}
	if r.Actions == nil {
		r.Actions = []core.RuleAction{}
	}
	now := time.Now()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	r.UpdatedAt = now
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return saveRuleTx(tx, r)
	})
}

func saveRuleTx(tx *gorm.DB, r *core.EdgeRule) error {
	requestedEnabled := r.Enabled
	if err := tx.Save(r).Error; err != nil {
		return err
	}
	if r.Enabled != requestedEnabled {
		if err := tx.Model(r).UpdateColumn("enabled", requestedEnabled).Error; err != nil {
			return err
		}
		r.Enabled = requestedEnabled
	}
	return nil
}

// DeleteRule 删除指定边缘规则。
func (s *Store) DeleteRule(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Delete(&core.EdgeRule{}, "id = ?", id).Error
}
