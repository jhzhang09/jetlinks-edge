package core

import (
	"context"
	"time"
)

// Author: jhzhang
// Date: 2026-12-19

// HistorySample 是可选的本地历史采样。默认关闭，避免 100ms 轮询把仅有一条连接的 SQLite 写满。
type HistorySample struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	GroupID   string    `json:"groupId" gorm:"type:varchar(64);index:idx_hist_group_time,priority:1"`
	TagID     string    `json:"tagId" gorm:"type:varchar(64);index"`
	Name      string    `json:"name" gorm:"type:varchar(128)"`
	ValueJSON string    `json:"-" gorm:"type:text"`
	Value     any       `json:"value,omitempty" gorm:"-"`
	Quality   string    `json:"quality" gorm:"type:varchar(16)"`
	Error     string    `json:"error,omitempty" gorm:"type:varchar(512)"`
	SampledAt time.Time `json:"sampledAt" gorm:"index:idx_hist_group_time,priority:2"`
}

// HistoryFilter 描述本地历史采样查询与导出条件。
type HistoryFilter struct {
	GroupID string
	TagID   string
	TagName string
	Quality string
	From    time.Time
	To      time.Time
	Limit   int
}

// HistoryStore 保存和查询本地历史采样。
type HistoryStore interface {
	InsertHistory(ctx context.Context, rows []HistorySample) error
	ListHistory(ctx context.Context, groupID string, since time.Time, limit int) ([]HistorySample, error)
	PruneHistory(ctx context.Context, before time.Time) error
}

// AuditEntry 记录一次管理面写操作，不保存请求体。
type AuditEntry struct {
	ID       uint      `json:"id" gorm:"primaryKey"`
	Time     time.Time `json:"time" gorm:"index"`
	Username string    `json:"username" gorm:"type:varchar(64);index"`
	Role     string    `json:"role" gorm:"type:varchar(32)"`
	Method   string    `json:"method" gorm:"type:varchar(8)"`
	Path     string    `json:"path" gorm:"type:varchar(256)"`
	Status   int       `json:"status"`
	ClientIP string    `json:"clientIp" gorm:"type:varchar(64)"`
}

// AuditFilter 描述审计记录的查询条件。
type AuditFilter struct {
	Username string
	Method   string
	Path     string
	Status   int
	Limit    int
}

// AuditStore 追加并查询管理操作审计。
type AuditStore interface {
	InsertAudit(ctx context.Context, entry *AuditEntry) error
	ListAudits(ctx context.Context, limit int) ([]AuditEntry, error)
}
