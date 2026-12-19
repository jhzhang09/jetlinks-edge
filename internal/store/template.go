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

// ListTemplates 列出所有已保存的设备模板。
func (s *Store) ListTemplates(ctx context.Context) ([]*core.DeviceTemplate, error) {
	var list []core.DeviceTemplate
	if err := s.db.WithContext(ctx).Order("updated_at desc, name asc").Find(&list).Error; err != nil {
		return nil, err
	}
	out := make([]*core.DeviceTemplate, 0, len(list))
	for i := range list {
		out = append(out, &list[i])
	}
	return out, nil
}

// GetTemplate 按 ID 查询单个设备模板。
func (s *Store) GetTemplate(ctx context.Context, id string) (*core.DeviceTemplate, error) {
	var tpl core.DeviceTemplate
	if err := s.db.WithContext(ctx).First(&tpl, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &tpl, nil
}

// SaveTemplate 新建或更新设备模板。
func (s *Store) SaveTemplate(ctx context.Context, tpl *core.DeviceTemplate) error {
	if tpl == nil {
		return errors.New("template cannot be nil")
	}
	tpl.Name = strings.TrimSpace(tpl.Name)
	tpl.Driver = strings.TrimSpace(tpl.Driver)
	if tpl.ID == "" {
		tpl.ID = uuid.NewString()
	}
	now := time.Now()
	if tpl.CreatedAt.IsZero() {
		tpl.CreatedAt = now
	}
	tpl.UpdatedAt = now
	if tpl.GroupConfig == nil {
		tpl.GroupConfig = map[string]interface{}{}
	}
	if tpl.Tags == nil {
		tpl.Tags = []core.TemplateTag{}
	}
	return saveTemplateTx(s.db.WithContext(ctx), tpl)
}

func saveTemplateTx(tx *gorm.DB, tpl *core.DeviceTemplate) error {
	return tx.Save(tpl).Error
}

// DeleteTemplate 删除指定 ID 的设备模板。
func (s *Store) DeleteTemplate(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Delete(&core.DeviceTemplate{}, "id = ?", id).Error
}
