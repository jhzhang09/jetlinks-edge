// Package store 提供南向连接、采集组、点位、北向应用和用户数据的持久化。
//
// 默认使用 SQLite（零依赖），可切换为 PostgreSQL（多实例共享配置）。
// 所有数据库访问通过 gorm 抽象，便于切换底层。
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	// SQLite 驱动使用 glebarez/sqlite（纯 Go 实现）。
	// 原因：gorm.io/driver/sqlite 底层依赖 mattn/go-sqlite3，需要 CGO；
	// 切换为 glebarez/sqlite 后可在 CGO_ENABLED=0 下完成交叉编译，
	// 符合 scripts/build-bundle.sh 的零依赖打包要求。
	"github.com/glebarez/sqlite"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/jhzhang09/jetlinks-edge/internal/auth"
	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

// ErrDuplicateTagName 表示同采集组下存在重名点位。
var ErrDuplicateTagName = errors.New("tag name already exists in group")

// User 用户表。
type User struct {
	ID           string    `gorm:"primaryKey;type:varchar(64)" json:"id"`
	Username     string    `gorm:"uniqueIndex;type:varchar(64)" json:"username"`
	PasswordHash string    `gorm:"type:varchar(256)" json:"-"`
	Role         string    `gorm:"type:varchar(32);default:'user'" json:"role"`
	TokenVersion int       `gorm:"default:1" json:"-"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// Store 是存储实现，对外暴露 gorm 风格的接口 + core.Store 接口。
type Store struct {
	db             *gorm.DB
	driver         string
	dsn            string
	backupDir      string
	backupInterval time.Duration
	backupMaxKeep  int
	backupCreated  atomic.Uint64
	lastBackupUnix atomic.Int64
	mu             sync.Mutex
	jwtSecret      string
	tokenTTL       time.Duration
	authSvc        *auth.Service
	auditPruneMu   sync.Mutex
	lastAuditPrune time.Time
	auditRetention time.Duration
	auditMaxRows   int
	cipher         *secretBox
}

// New 创建存储实例。
func New(cfg config.StorageConfig) (*Store, error) {
	cipherBox, err := newSecretBox(cfg.EncryptionKey)
	if err != nil {
		return nil, err
	}
	gormCfg := &gorm.Config{
		Logger: logger.New(log.New(os.Stdout, "\r\n", log.LstdFlags), logger.Config{
			SlowThreshold:             200 * time.Millisecond,
			LogLevel:                  logger.Warn,
			IgnoreRecordNotFoundError: true,
			Colorful:                  true,
		}),
	}
	var db *gorm.DB
	drv := strings.ToLower(strings.TrimSpace(cfg.Driver))
	if drv == "" {
		drv = "sqlite"
	}
	backupDir := ""
	switch drv {
	case "sqlite":
		// 自动创建父目录（排除内存库 URI）
		isMemory := strings.HasPrefix(cfg.DSN, ":memory:") || strings.HasPrefix(cfg.DSN, "file:")
		dir := filepath.Dir(cfg.DSN)
		if dir != "" && dir != "." && !isMemory {
			_ = os.MkdirAll(dir, 0755)
		}
		if !isMemory && cfg.DSN != "" {
			backupDir = filepath.Join(dir, "backups")
		}
		db, err = gorm.Open(sqlite.Open(cfg.DSN), gormCfg)
		if err == nil {
			if sqlDB, dbErr := db.DB(); dbErr == nil {
				sqlDB.SetMaxOpenConns(1)
				sqlDB.SetConnMaxLifetime(0)
			}
			for _, pragma := range []string{
				"PRAGMA journal_mode=WAL;",
				"PRAGMA busy_timeout=5000;",
				"PRAGMA foreign_keys=ON;",
				"PRAGMA synchronous=NORMAL;",
			} {
				if pErr := db.Exec(pragma).Error; pErr != nil {
					return nil, fmt.Errorf("apply sqlite pragma %q: %w", pragma, pErr)
				}
			}
		}
	case "postgres", "postgresql":
		drv = "postgres"
		db, err = gorm.Open(postgres.Open(cfg.DSN), gormCfg)
	default:
		return nil, fmt.Errorf("unsupported storage driver: %s", cfg.Driver)
	}
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	return &Store{
		db:             db,
		driver:         drv,
		dsn:            cfg.DSN,
		backupDir:      backupDir,
		backupMaxKeep:  defaultBackupMaxKeep,
		auditRetention: 30 * 24 * time.Hour,
		auditMaxRows:   5000,
		cipher:         cipherBox,
	}, nil
}

// Close 关闭底层数据库连接池。
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// SetAuthConfig 注入 JWT 签名密钥与有效期。
func (s *Store) SetAuthConfig(secret string, tokenTTL time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jwtSecret = secret
	s.tokenTTL = tokenTTL
	s.authSvc = auth.NewService(s, secret, tokenTTL, false)
}

func (s *Store) getAuthService() *auth.Service {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.authSvc == nil {
		s.authSvc = auth.NewService(s, s.jwtSecret, s.tokenTTL, false)
	}
	return s.authSvc
}

// DB 暴露底层 gorm（用于 Web handler 直接查询）。
func (s *Store) DB() *gorm.DB { return s.db }

// Ping 验证底层数据库连接是否可用。
func (s *Store) Ping(ctx context.Context) error {
	db, err := s.db.DB()
	if err != nil {
		return err
	}
	return db.PingContext(ctx)
}

// Migrate 自动迁移表结构。
func (s *Store) Migrate() error {
	err := s.db.AutoMigrate(
		&core.Connection{},
		&core.Group{},
		&core.Tag{},
		&User{},
		&core.NorthApp{},
		&core.GroupNorthAppBinding{},
		&core.DeviceTemplate{},
		&core.AlarmRecord{},
		&core.EdgeRule{},
		&core.RuleRuntimeRecord{},
		&core.HistorySample{},
		&core.AuditEntry{},
	)
	if err != nil {
		return err
	}
	if err := s.runDataMigration(); err != nil {
		return err
	}
	return s.migrateNorthAppBindings()
}

// migrateNorthAppBindings 将旧 north_app_id 逗号列表幂等迁移到权威关系表并清空旧列。
// 这样后续通过关系表解绑北向应用后，重启不会再从旧列复活已删除的绑定。
func (s *Store) migrateNorthAppBindings() error {
	if !s.db.Migrator().HasColumn("groups", "north_app_id") {
		return nil
	}
	type legacyBinding struct {
		GroupID    string `gorm:"column:id"`
		NorthAppID string `gorm:"column:north_app_id"`
	}
	var groups []legacyBinding
	if err := s.db.Raw("SELECT id, north_app_id FROM groups WHERE north_app_id IS NOT NULL AND north_app_id <> ''").Scan(&groups).Error; err != nil {
		return err
	}
	if len(groups) == 0 {
		return nil
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		for _, group := range groups {
			for _, appID := range splitNorthAppIDs(group.NorthAppID) {
				binding := core.GroupNorthAppBinding{GroupID: group.GroupID, NorthAppID: appID}
				if err := tx.Where("group_id = ? AND north_app_id = ?", group.GroupID, appID).
					FirstOrCreate(&binding).Error; err != nil {
					return err
				}
			}
		}
		return tx.Exec("UPDATE groups SET north_app_id = '' WHERE north_app_id IS NOT NULL AND north_app_id <> ''").Error
	})
}

func (s *Store) runDataMigration() error {
	if !s.db.Migrator().HasColumn(&core.Group{}, "driver") {
		return nil
	}
	type TempGroup struct {
		ID         string `gorm:"column:id"`
		Name       string `gorm:"column:name"`
		Driver     string `gorm:"column:driver"`
		ConfigJSON string `gorm:"column:config"`
	}
	var oldGroups []TempGroup
	err := s.db.Raw("SELECT id, name, driver, config FROM groups WHERE driver IS NOT NULL AND driver != '' AND (connection_id IS NULL OR connection_id = '')").Scan(&oldGroups).Error
	if err != nil {
		return err
	}
	if len(oldGroups) == 0 {
		return nil
	}

	for _, og := range oldGroups {
		connID := "conn_" + og.ID
		conn := &core.Connection{
			ID:          connID,
			Name:        og.Name + " 通道",
			Description: "由旧版采集组自动迁移创建的南向连接",
			Driver:      og.Driver,
			Enabled:     true,
			ConfigJSON:  og.ConfigJSON,
			CreatedAt:   time.Now(),
			UpdatedAt:   time.Now(),
		}

		var oldConfig map[string]interface{}
		if og.ConfigJSON != "" {
			if err := json.Unmarshal([]byte(og.ConfigJSON), &oldConfig); err != nil {
				return fmt.Errorf("decode legacy group %s config: %w", og.ID, err)
			}
		}

		newGroupConfig := map[string]interface{}{}
		if oldConfig != nil {
			if uid, ok := oldConfig["unitId"]; ok {
				newGroupConfig["unitId"] = uid
			}
		}
		newGroupConfigJSON := "{}"
		if len(newGroupConfig) > 0 {
			b, err := json.Marshal(newGroupConfig)
			if err != nil {
				return fmt.Errorf("encode migrated group %s config: %w", og.ID, err)
			}
			newGroupConfigJSON = string(b)
		}

		if err := s.db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Save(conn).Error; err != nil {
				return err
			}
			return tx.Exec("UPDATE groups SET connection_id = ?, config = ?, driver = '' WHERE id = ?", connID, newGroupConfigJSON, og.ID).Error
		}); err != nil {
			return err
		}
	}
	return nil
}

// SeedDefaultUser 仅在用户表为空时创建默认账号。
func (s *Store) SeedDefaultUser(username, password string) error {
	if username == "" {
		return nil
	}
	var count int64
	if err := s.db.Model(&User{}).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return s.db.Create(&User{
		ID:           username,
		Username:     username,
		PasswordHash: string(hash),
		Role:         "admin",
		TokenVersion: 1,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}).Error
}

// ============ core.Store 实现 ============

// PopulateGroupDriver 按采集组引用的南向连接填充运行时 Driver 字段。
func (s *Store) PopulateGroupDriver(g *core.Group) error {
	if g == nil || g.ConnectionID == "" {
		return nil
	}
	var conn core.Connection
	if err := s.db.First(&conn, "id = ?", g.ConnectionID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	g.Driver = conn.Driver
	return nil
}

// HasGroupsByConnection 返回是否存在依赖指定南向连接的采集组。
func (s *Store) HasGroupsByConnection(ctx context.Context, connID string) (bool, error) {
	var count int64
	if err := s.db.WithContext(ctx).Model(&core.Group{}).Where("connection_id = ?", connID).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func (s *Store) ListGroups(ctx context.Context) ([]*core.Group, error) {
	var gs []core.Group
	if err := s.db.WithContext(ctx).Find(&gs).Error; err != nil {
		return nil, err
	}
	if err := s.populateGroupBindings(ctx, gs); err != nil {
		return nil, err
	}
	connIDs := make([]string, 0, len(gs))
	for _, g := range gs {
		if g.ConnectionID != "" {
			connIDs = append(connIDs, g.ConnectionID)
		}
	}
	connMap := make(map[string]string)
	if len(connIDs) > 0 {
		var conns []core.Connection
		if err := s.db.WithContext(ctx).Where("id IN ?", connIDs).Find(&conns).Error; err != nil {
			return nil, err
		}
		for _, c := range conns {
			connMap[c.ID] = c.Driver
		}
	}
	out := make([]*core.Group, 0, len(gs))
	for i := range gs {
		if err := s.decryptGroup(&gs[i]); err != nil {
			return nil, fmt.Errorf("decode group %s: %w", gs[i].ID, err)
		}
		gs[i].Interval = time.Duration(gs[i].IntervalMs) * time.Millisecond
		if drv, ok := connMap[gs[i].ConnectionID]; ok {
			gs[i].Driver = drv
		}
		out = append(out, &gs[i])
	}
	return out, nil
}

func (s *Store) ListEnabledGroups(ctx context.Context) ([]*core.Group, error) {
	var gs []core.Group
	if err := s.db.WithContext(ctx).Where("enabled = ?", true).Find(&gs).Error; err != nil {
		return nil, err
	}
	if err := s.populateGroupBindings(ctx, gs); err != nil {
		return nil, err
	}
	connIDs := make([]string, 0, len(gs))
	for _, g := range gs {
		if g.ConnectionID != "" {
			connIDs = append(connIDs, g.ConnectionID)
		}
	}
	connMap := make(map[string]string)
	if len(connIDs) > 0 {
		var conns []core.Connection
		if err := s.db.WithContext(ctx).Where("id IN ?", connIDs).Find(&conns).Error; err != nil {
			return nil, err
		}
		for _, c := range conns {
			connMap[c.ID] = c.Driver
		}
	}
	out := make([]*core.Group, 0, len(gs))
	for i := range gs {
		if err := s.decryptGroup(&gs[i]); err != nil {
			return nil, fmt.Errorf("decode group %s: %w", gs[i].ID, err)
		}
		gs[i].Interval = time.Duration(gs[i].IntervalMs) * time.Millisecond
		if drv, ok := connMap[gs[i].ConnectionID]; ok {
			gs[i].Driver = drv
		}
		out = append(out, &gs[i])
	}
	return out, nil
}

func (s *Store) GetGroup(ctx context.Context, id string) (*core.Group, error) {
	var g core.Group
	if err := s.db.WithContext(ctx).First(&g, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if err := s.decryptGroup(&g); err != nil {
		return nil, fmt.Errorf("decode group %s: %w", g.ID, err)
	}
	groups := []core.Group{g}
	if err := s.populateGroupBindings(ctx, groups); err != nil {
		return nil, err
	}
	g = groups[0]
	g.Interval = time.Duration(g.IntervalMs) * time.Millisecond
	if err := s.PopulateGroupDriver(&g); err != nil {
		return nil, err
	}
	return &g, nil
}

func (s *Store) decryptGroup(g *core.Group) error {
	plainCfg, err := s.decryptConfig(g.ConfigJSON)
	if err != nil {
		return err
	}
	g.ConfigJSON = plainCfg
	plainKey, err := s.decryptConfig(g.Device.SecureKey)
	if err != nil {
		return err
	}
	g.Device.SecureKey = plainKey
	return g.UnmarshalConfig()
}

func (s *Store) encryptGroupFields(g *core.Group) (restore func(), err error) {
	origCfg := g.ConfigJSON
	origKey := g.Device.SecureKey
	encCfg, err := s.encryptConfig(g.ConfigJSON)
	if err != nil {
		return nil, err
	}
	encKey, err := s.encryptConfig(g.Device.SecureKey)
	if err != nil {
		return nil, err
	}
	g.ConfigJSON = encCfg
	g.Device.SecureKey = encKey
	return func() {
		g.ConfigJSON = origCfg
		g.Device.SecureKey = origKey
	}, nil
}

func (s *Store) SaveGroup(ctx context.Context, g *core.Group) error {
	return s.persistGroup(ctx, g, false)
}

// CreateGroup 新建采集组及其北向绑定，已存在的主键不会被覆盖。
func (s *Store) CreateGroup(ctx context.Context, g *core.Group) error {
	return s.persistGroup(ctx, g, true)
}

func (s *Store) persistGroup(ctx context.Context, g *core.Group, create bool) error {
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
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return saveGroupTx(tx, g, create)
	})
}

func saveGroupTx(tx *gorm.DB, g *core.Group, create bool) error {
	requestedEnabled := g.Enabled
	var result *gorm.DB
	if create {
		result = tx.Create(g)
	} else {
		result = tx.Save(g)
	}
	if err := result.Error; err != nil {
		return err
	}
	if create && g.Enabled != requestedEnabled {
		if err := tx.Model(g).UpdateColumn("enabled", requestedEnabled).Error; err != nil {
			return err
		}
		g.Enabled = requestedEnabled
	}
	var existingBindings []core.GroupNorthAppBinding
	if err := tx.Where("group_id = ?", g.ID).Find(&existingBindings).Error; err != nil {
		return err
	}
	existingByApp := make(map[string]core.GroupNorthAppBinding, len(existingBindings))
	for _, eb := range existingBindings {
		existingByApp[eb.NorthAppID] = eb
	}
	providedCfgByApp := make(map[string]map[string]interface{}, len(g.Bindings))
	for _, b := range g.Bindings {
		if strings.TrimSpace(b.NorthAppID) == "" {
			continue
		}
		providedCfgByApp[strings.TrimSpace(b.NorthAppID)] = b.Config
	}

	var targetAppIDs []string
	if strings.TrimSpace(g.NorthAppID) != "" {
		targetAppIDs = splitNorthAppIDs(g.NorthAppID)
	} else if len(g.Bindings) > 0 {
		seen := make(map[string]struct{}, len(g.Bindings))
		for _, b := range g.Bindings {
			appID := strings.TrimSpace(b.NorthAppID)
			if appID == "" {
				continue
			}
			if _, ok := seen[appID]; ok {
				continue
			}
			seen[appID] = struct{}{}
			targetAppIDs = append(targetAppIDs, appID)
		}
	}

	if err := tx.Where("group_id = ?", g.ID).Delete(&core.GroupNorthAppBinding{}).Error; err != nil {
		return err
	}
	savedBindings := make([]core.GroupNorthAppBinding, 0, len(targetAppIDs))
	for _, appID := range targetAppIDs {
		cfg := providedCfgByApp[appID]
		createdAt := time.Now()
		if prev, ok := existingByApp[appID]; ok {
			if cfg == nil {
				cfg = prev.Config
			}
			if !prev.CreatedAt.IsZero() {
				createdAt = prev.CreatedAt
			}
		}
		binding := core.GroupNorthAppBinding{
			GroupID:    g.ID,
			NorthAppID: appID,
			Config:     cfg,
			CreatedAt:  createdAt,
		}
		if err := tx.Create(&binding).Error; err != nil {
			return err
		}
		savedBindings = append(savedBindings, binding)
	}
	g.Bindings = savedBindings
	g.NorthAppID = strings.Join(targetAppIDs, ",")
	return nil
}

func (s *Store) DeleteGroup(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("group_id = ?", id).Delete(&core.GroupNorthAppBinding{}).Error; err != nil {
			return err
		}
		if err := tx.Where("group_id = ?", id).Delete(&core.Tag{}).Error; err != nil {
			return err
		}
		return tx.Delete(&core.Group{}, "id = ?", id).Error
	})
}

func (s *Store) SaveTag(ctx context.Context, t *core.Tag) error {
	if err := t.MarshalConfig(); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return saveTagTx(tx, t)
	})
}

// ApplyTagChanges 在一个事务里删除并保存同一批点位。中途失败时两边都不会留下。
func (s *Store) ApplyTagChanges(ctx context.Context, deletes []string, upserts []core.Tag) error {
	for i := range upserts {
		if err := upserts[i].MarshalConfig(); err != nil {
			return err
		}
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, id := range deletes {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if err := tx.Delete(&core.Tag{}, "id = ?", id).Error; err != nil {
				return err
			}
		}
		for i := range upserts {
			if err := saveTagTx(tx, &upserts[i]); err != nil {
				return err
			}
		}
		return nil
	})
}

func saveTagTx(tx *gorm.DB, t *core.Tag) error {
	if t.Name != "" {
		var dup int64
		if err := tx.Model(&core.Tag{}).
			Where("group_id = ? AND name = ? AND id <> ?", t.GroupID, t.Name, t.ID).
			Count(&dup).Error; err != nil {
			return err
		}
		if dup > 0 {
			return ErrDuplicateTagName
		}
	}
	return tx.Save(t).Error
}

func (s *Store) DeleteTag(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Delete(&core.Tag{}, "id = ?", id).Error
}

func (s *Store) ListTagsByGroup(ctx context.Context, groupID string) ([]*core.Tag, error) {
	var ts []core.Tag
	if err := s.db.WithContext(ctx).Where("group_id = ?", groupID).Find(&ts).Error; err != nil {
		return nil, err
	}
	out := make([]*core.Tag, 0, len(ts))
	for i := range ts {
		if err := ts[i].UnmarshalConfig(); err != nil {
			return nil, fmt.Errorf("decode tag %s: %w", ts[i].ID, err)
		}
		out = append(out, &ts[i])
	}
	return out, nil
}

func (s *Store) GetTag(ctx context.Context, id string) (*core.Tag, error) {
	var t core.Tag
	if err := s.db.WithContext(ctx).First(&t, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if err := t.UnmarshalConfig(); err != nil {
		return nil, fmt.Errorf("decode tag %s: %w", t.ID, err)
	}
	return &t, nil
}

// ============ NorthApp 实现 ============

func (s *Store) decryptNorthApp(n *core.NorthApp) error {
	plain, err := s.decryptConfig(n.ConfigJSON)
	if err != nil {
		return err
	}
	n.ConfigJSON = plain
	return n.UnmarshalConfig()
}

func (s *Store) ListNorthApps(ctx context.Context) ([]*core.NorthApp, error) {
	var ns []core.NorthApp
	if err := s.db.WithContext(ctx).Order("created_at desc").Find(&ns).Error; err != nil {
		return nil, err
	}
	out := make([]*core.NorthApp, 0, len(ns))
	for i := range ns {
		if err := s.decryptNorthApp(&ns[i]); err != nil {
			return nil, fmt.Errorf("decode north app %s: %w", ns[i].ID, err)
		}
		out = append(out, &ns[i])
	}
	return out, nil
}

func (s *Store) ListEnabledNorthApps(ctx context.Context) ([]*core.NorthApp, error) {
	var ns []core.NorthApp
	if err := s.db.WithContext(ctx).Where("enabled = ?", true).Find(&ns).Error; err != nil {
		return nil, err
	}
	out := make([]*core.NorthApp, 0, len(ns))
	for i := range ns {
		if err := s.decryptNorthApp(&ns[i]); err != nil {
			return nil, fmt.Errorf("decode north app %s: %w", ns[i].ID, err)
		}
		out = append(out, &ns[i])
	}
	return out, nil
}

func (s *Store) GetNorthApp(ctx context.Context, id string) (*core.NorthApp, error) {
	var n core.NorthApp
	if err := s.db.WithContext(ctx).First(&n, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if err := s.decryptNorthApp(&n); err != nil {
		return nil, fmt.Errorf("decode north app %s: %w", n.ID, err)
	}
	return &n, nil
}

func (s *Store) SaveNorthApp(ctx context.Context, n *core.NorthApp) error {
	return s.persistNorthApp(ctx, n, false)
}

// CreateNorthApp 新建北向应用，已存在的主键不会被覆盖。
func (s *Store) CreateNorthApp(ctx context.Context, n *core.NorthApp) error {
	return s.persistNorthApp(ctx, n, true)
}

func (s *Store) persistNorthApp(ctx context.Context, n *core.NorthApp, create bool) error {
	if n.CreatedAt.IsZero() {
		n.CreatedAt = time.Now()
	}
	n.UpdatedAt = time.Now()
	if err := n.MarshalConfig(); err != nil {
		return err
	}
	origCfg := n.ConfigJSON
	encCfg, err := s.encryptConfig(n.ConfigJSON)
	if err != nil {
		return err
	}
	n.ConfigJSON = encCfg
	defer func() { n.ConfigJSON = origCfg }()
	if create {
		requestedEnabled := n.Enabled
		return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(n).Error; err != nil {
				return err
			}
			if n.Enabled != requestedEnabled {
				if err := tx.Model(n).UpdateColumn("enabled", requestedEnabled).Error; err != nil {
					return err
				}
				n.Enabled = requestedEnabled
			}
			return nil
		})
	}
	return s.db.WithContext(ctx).Save(n).Error
}

func (s *Store) DeleteNorthApp(ctx context.Context, id string) error {
	// 解除所有引用此 NorthApp 的采集组关系。
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("north_app_id = ?", id).Delete(&core.GroupNorthAppBinding{}).Error; err != nil {
			return err
		}
		return tx.Delete(&core.NorthApp{}, "id = ?", id).Error
	})
}

func splitNorthAppIDs(ids string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, id := range strings.Split(ids, ",") {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func (s *Store) populateGroupBindings(ctx context.Context, groups []core.Group) error {
	if len(groups) == 0 {
		return nil
	}
	groupIDs := make([]string, 0, len(groups))
	for i := range groups {
		groupIDs = append(groupIDs, groups[i].ID)
	}
	var bindings []core.GroupNorthAppBinding
	if err := s.db.WithContext(ctx).
		Where("group_id IN ?", groupIDs).
		Order("created_at asc, north_app_id asc").
		Find(&bindings).Error; err != nil {
		return err
	}
	byGroupIDs := make(map[string][]string)
	byGroupBindings := make(map[string][]core.GroupNorthAppBinding)
	for _, binding := range bindings {
		byGroupIDs[binding.GroupID] = append(byGroupIDs[binding.GroupID], binding.NorthAppID)
		byGroupBindings[binding.GroupID] = append(byGroupBindings[binding.GroupID], binding)
	}
	for i := range groups {
		groups[i].NorthAppID = strings.Join(byGroupIDs[groups[i].ID], ",")
		groups[i].Bindings = byGroupBindings[groups[i].ID]
	}
	return nil
}

var _ core.BindingLoader = (*Store)(nil)

// ListBindings 查询采集组与北向应用绑定列表，支持按 groupId 和 northAppId 过滤。
func (s *Store) ListBindings(ctx context.Context, groupID, northAppID string) ([]core.GroupNorthAppBinding, error) {
	q := s.db.WithContext(ctx).Model(&core.GroupNorthAppBinding{})
	if groupID != "" {
		q = q.Where("group_id = ?", groupID)
	}
	if northAppID != "" {
		q = q.Where("north_app_id = ?", northAppID)
	}
	var out []core.GroupNorthAppBinding
	if err := q.Order("created_at asc, group_id asc, north_app_id asc").Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// GetBinding 查询单条采集组与北向应用绑定记录。
func (s *Store) GetBinding(ctx context.Context, groupID, northAppID string) (*core.GroupNorthAppBinding, error) {
	var b core.GroupNorthAppBinding
	if err := s.db.WithContext(ctx).First(&b, "group_id = ? AND north_app_id = ?", groupID, northAppID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &b, nil
}

// SaveBinding 新增或更新单条采集组与北向应用绑定配置。
func (s *Store) SaveBinding(ctx context.Context, b *core.GroupNorthAppBinding) error {
	if b == nil {
		return errors.New("binding cannot be nil")
	}
	b.GroupID = strings.TrimSpace(b.GroupID)
	b.NorthAppID = strings.TrimSpace(b.NorthAppID)
	if b.GroupID == "" || b.NorthAppID == "" {
		return errors.New("groupId and northAppId are required")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return saveBindingTx(tx, b)
	})
}

func saveBindingTx(tx *gorm.DB, b *core.GroupNorthAppBinding) error {
	var prev core.GroupNorthAppBinding
	err := tx.First(&prev, "group_id = ? AND north_app_id = ?", b.GroupID, b.NorthAppID).Error
	if err == nil {
		if b.CreatedAt.IsZero() {
			b.CreatedAt = prev.CreatedAt
		}
		return tx.Save(b).Error
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now()
	}
	return tx.Create(b).Error
}

// DeleteBinding 删除单条采集组与北向应用绑定关系。
func (s *Store) DeleteBinding(ctx context.Context, groupID, northAppID string) error {
	return s.db.WithContext(ctx).
		Delete(&core.GroupNorthAppBinding{}, "group_id = ? AND north_app_id = ?", groupID, northAppID).Error
}

// ============ 鉴权仓储与兼容封装 ============

// Claims 保留类型别名，实际实现已拆分至 internal/auth。
type Claims = auth.Claims

func toAuthUser(u *User) *auth.User {
	if u == nil {
		return nil
	}
	return &auth.User{
		ID:           u.ID,
		Username:     u.Username,
		PasswordHash: u.PasswordHash,
		Role:         u.Role,
		TokenVersion: u.TokenVersion,
		CreatedAt:    u.CreatedAt,
		UpdatedAt:    u.UpdatedAt,
	}
}

func fromAuthUser(u *auth.User) *User {
	if u == nil {
		return nil
	}
	return &User{
		ID:           u.ID,
		Username:     u.Username,
		PasswordHash: u.PasswordHash,
		Role:         u.Role,
		TokenVersion: u.TokenVersion,
		CreatedAt:    u.CreatedAt,
		UpdatedAt:    u.UpdatedAt,
	}
}

// GetUserByUsername 按用户名查询用户（实现 auth.UserStore）。
func (s *Store) GetUserByUsername(ctx context.Context, username string) (*auth.User, error) {
	var u User
	if err := s.db.WithContext(ctx).Where("username = ?", username).First(&u).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return toAuthUser(&u), nil
}

// GetUserByID 按 ID 查询用户（实现 auth.UserStore）。
func (s *Store) GetUserByID(ctx context.Context, id string) (*auth.User, error) {
	var u User
	if err := s.db.WithContext(ctx).First(&u, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return toAuthUser(&u), nil
}

// UpdateUserPassword 更新密码哈希并递增 TokenVersion 使旧令牌失效。
func (s *Store) UpdateUserPassword(ctx context.Context, userID, passwordHash string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var u User
		if err := tx.First(&u, "id = ?", userID).Error; err != nil {
			return err
		}
		nextVersion := u.TokenVersion + 1
		if nextVersion < 2 {
			nextVersion = 2
		}
		return tx.Model(&User{}).Where("id = ?", userID).Updates(map[string]interface{}{
			"password_hash": passwordHash,
			"token_version": nextVersion,
			"updated_at":    time.Now(),
		}).Error
	})
}

// BumpUserTokenVersion 递增用户 TokenVersion 以在登出或权限变更后立即吊销历史令牌。
func (s *Store) BumpUserTokenVersion(ctx context.Context, userID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var u User
		if err := tx.First(&u, "id = ?", userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		nextVersion := u.TokenVersion + 1
		if nextVersion < 2 {
			nextVersion = 2
		}
		return tx.Model(&User{}).Where("id = ?", userID).Updates(map[string]interface{}{
			"token_version": nextVersion,
			"updated_at":    time.Now(),
		}).Error
	})
}

// Login 登录（兼容旧调用方，内部委托 auth.Service）。
func (s *Store) Login(username, password string) (string, *User, error) {
	tk, u, err := s.getAuthService().Login(context.Background(), username, password)
	if err != nil {
		return "", nil, err
	}
	return tk, fromAuthUser(u), nil
}

// ParseToken 解析 JWT（兼容旧调用方）。
func (s *Store) ParseToken(tokenStr string) (*Claims, error) {
	return s.getAuthService().ParseToken(tokenStr)
}

// ChangePassword 修改用户密码（兼容旧调用方）。
func (s *Store) ChangePassword(userID, oldPassword, newPassword string) error {
	return s.getAuthService().ChangePassword(context.Background(), userID, oldPassword, newPassword)
}

// ============ Connection 实现 ============

func (s *Store) decryptConnection(conn *core.Connection) error {
	plain, err := s.decryptConfig(conn.ConfigJSON)
	if err != nil {
		return err
	}
	conn.ConfigJSON = plain
	return conn.UnmarshalConfig()
}

func (s *Store) ListConnections(ctx context.Context) ([]*core.Connection, error) {
	var conns []core.Connection
	if err := s.db.WithContext(ctx).Order("created_at desc").Find(&conns).Error; err != nil {
		return nil, err
	}
	out := make([]*core.Connection, 0, len(conns))
	for i := range conns {
		if err := s.decryptConnection(&conns[i]); err != nil {
			return nil, fmt.Errorf("decode connection %s: %w", conns[i].ID, err)
		}
		out = append(out, &conns[i])
	}
	return out, nil
}

func (s *Store) ListEnabledConnections(ctx context.Context) ([]*core.Connection, error) {
	var conns []core.Connection
	if err := s.db.WithContext(ctx).Where("enabled = ?", true).Find(&conns).Error; err != nil {
		return nil, err
	}
	out := make([]*core.Connection, 0, len(conns))
	for i := range conns {
		if err := s.decryptConnection(&conns[i]); err != nil {
			return nil, fmt.Errorf("decode connection %s: %w", conns[i].ID, err)
		}
		out = append(out, &conns[i])
	}
	return out, nil
}

func (s *Store) GetConnection(ctx context.Context, id string) (*core.Connection, error) {
	var conn core.Connection
	if err := s.db.WithContext(ctx).First(&conn, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if err := s.decryptConnection(&conn); err != nil {
		return nil, fmt.Errorf("decode connection %s: %w", conn.ID, err)
	}
	return &conn, nil
}

func (s *Store) SaveConnection(ctx context.Context, conn *core.Connection) error {
	return s.persistConnection(ctx, conn, false)
}

// CreateConnection 新建物理连接，已存在的主键不会被覆盖。
func (s *Store) CreateConnection(ctx context.Context, conn *core.Connection) error {
	return s.persistConnection(ctx, conn, true)
}

func (s *Store) persistConnection(ctx context.Context, conn *core.Connection, create bool) error {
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
	if create {
		requestedEnabled := conn.Enabled
		return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(conn).Error; err != nil {
				return err
			}
			if conn.Enabled != requestedEnabled {
				if err := tx.Model(conn).UpdateColumn("enabled", requestedEnabled).Error; err != nil {
					return err
				}
				conn.Enabled = requestedEnabled
			}
			return nil
		})
	}
	return s.db.WithContext(ctx).Save(conn).Error
}

func (s *Store) DeleteConnection(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var groups []core.Group
		if err := tx.Where("connection_id = ?", id).Find(&groups).Error; err != nil {
			return err
		}
		for _, g := range groups {
			if err := tx.Where("group_id = ?", g.ID).Delete(&core.GroupNorthAppBinding{}).Error; err != nil {
				return err
			}
			if err := tx.Where("group_id = ?", g.ID).Delete(&core.Tag{}).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("connection_id = ?", id).Delete(&core.Group{}).Error; err != nil {
			return err
		}
		return tx.Delete(&core.Connection{}, "id = ?", id).Error
	})
}
