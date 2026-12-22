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

// ConfigSnapshot 是一次配置导入要落库的实体。调用方需要先完成校验和密钥合并。
type ConfigSnapshot struct {
	Connections []core.Connection
	NorthApps   []core.NorthApp
	Groups      []core.Group
	Bindings    []core.GroupNorthAppBinding
	Tags        []core.Tag
	Templates   []core.DeviceTemplate
	Rules       []core.EdgeRule
}

// ApplyConfigSnapshot 在一个事务中写入配置快照。replace 为真时先清空配置表，失败则整批回滚。
// 不删除告警历史。热加载必须等本方法成功返回后再做。
func (s *Store) ApplyConfigSnapshot(ctx context.Context, snap ConfigSnapshot, replace bool) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if replace {
			if err := deleteConfigTablesTx(tx); err != nil {
				return err
			}
		}
		for i := range snap.Connections {
			if err := s.saveConnectionInTx(tx, &snap.Connections[i]); err != nil {
				return err
			}
		}
		for i := range snap.NorthApps {
			if err := s.saveNorthAppInTx(tx, &snap.NorthApps[i]); err != nil {
				return err
			}
		}
		for i := range snap.Groups {
			if err := s.saveImportedGroupTx(tx, &snap.Groups[i]); err != nil {
				return err
			}
		}
		for i := range snap.Bindings {
			b := snap.Bindings[i]
			b.GroupID = strings.TrimSpace(b.GroupID)
			b.NorthAppID = strings.TrimSpace(b.NorthAppID)
			if b.GroupID == "" || b.NorthAppID == "" {
				return errors.New("groupId and northAppId are required")
			}
			if err := saveBindingTx(tx, &b); err != nil {
				return err
			}
		}
		for i := range snap.Tags {
			snap.Tags[i].SyncLegacyToConfig()
			if err := snap.Tags[i].MarshalConfig(); err != nil {
				return err
			}
			if err := saveTagTx(tx, &snap.Tags[i]); err != nil {
				return err
			}
		}
		for i := range snap.Templates {
			if err := prepareTemplate(&snap.Templates[i]); err != nil {
				return err
			}
			if err := saveTemplateTx(tx, &snap.Templates[i]); err != nil {
				return err
			}
		}
		for i := range snap.Rules {
			prepareRule(&snap.Rules[i])
			if err := saveRuleTx(tx, &snap.Rules[i]); err != nil {
				return err
			}
			if err := tx.Model(&snap.Rules[i]).UpdateColumn("enabled", snap.Rules[i].Enabled).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func deleteConfigTablesTx(tx *gorm.DB) error {
	models := []any{
		&core.Tag{},
		&core.GroupNorthAppBinding{},
		&core.Group{},
		&core.Connection{},
		&core.NorthApp{},
		&core.DeviceTemplate{},
		&core.EdgeRule{},
	}
	for _, model := range models {
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(model).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) saveConnectionInTx(tx *gorm.DB, conn *core.Connection) error {
	if conn.CreatedAt.IsZero() {
		conn.CreatedAt = time.Now()
	}
	conn.UpdatedAt = time.Now()
	if err := conn.MarshalConfig(); err != nil {
		return err
	}
	origCfg := conn.ConfigJSON
	encCfg, err := s.encryptConfig(conn.ConfigJSON)
	if err != nil {
		return err
	}
	conn.ConfigJSON = encCfg
	defer func() { conn.ConfigJSON = origCfg }()

	requested := conn.Enabled
	if err := tx.Save(conn).Error; err != nil {
		return err
	}
	if err := tx.Model(conn).UpdateColumn("enabled", requested).Error; err != nil {
		return err
	}
	conn.Enabled = requested
	return nil
}

func (s *Store) saveNorthAppInTx(tx *gorm.DB, app *core.NorthApp) error {
	if app.CreatedAt.IsZero() {
		app.CreatedAt = time.Now()
	}
	app.UpdatedAt = time.Now()
	if err := app.MarshalConfig(); err != nil {
		return err
	}
	origCfg := app.ConfigJSON
	encCfg, err := s.encryptConfig(app.ConfigJSON)
	if err != nil {
		return err
	}
	app.ConfigJSON = encCfg
	defer func() { app.ConfigJSON = origCfg }()

	requested := app.Enabled
	if err := tx.Save(app).Error; err != nil {
		return err
	}
	if err := tx.Model(app).UpdateColumn("enabled", requested).Error; err != nil {
		return err
	}
	app.Enabled = requested
	return nil
}

func (s *Store) saveImportedGroupTx(tx *gorm.DB, g *core.Group) error {
	if err := g.MarshalConfig(); err != nil {
		return err
	}
	restore, err := s.encryptGroupFields(g)
	if err != nil {
		return err
	}
	defer restore()
	if g.IntervalMs == 0 {
		g.IntervalMs = 1000
	}
	requested := g.Enabled
	if err := saveGroupTx(tx, g, false); err != nil {
		return err
	}
	if err := tx.Model(g).UpdateColumn("enabled", requested).Error; err != nil {
		return err
	}
	g.Enabled = requested
	return nil
}

func prepareTemplate(tpl *core.DeviceTemplate) error {
	if tpl == nil {
		return nil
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
	return nil
}

func prepareRule(r *core.EdgeRule) {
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
}
