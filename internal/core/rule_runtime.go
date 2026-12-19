package core

import (
	"context"
	"time"
)

// Author: jhzhang
// Date: 2026-12-19

// RuleRuntimeRecord 保存一条规则在某个采集组上的持续计时和活动告警标记。
// 进程重启后用它恢复去抖，而不是把持续时长从零再计一遍。
type RuleRuntimeRecord struct {
	Key          string    `json:"key" gorm:"primaryKey;type:varchar(160)"`
	RuleID       string    `json:"ruleId" gorm:"type:varchar(64);index"`
	GroupID      string    `json:"groupId" gorm:"type:varchar(64);index"`
	PendingSince time.Time `json:"pendingSince"`
	LastFired    time.Time `json:"lastFired"`
	ActiveAlarm  bool      `json:"activeAlarm"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// RuleRuntimeStore 是可选的规则运行态仓储。没有实现时规则仍只活在内存里。
type RuleRuntimeStore interface {
	ListRuleRuntimes(ctx context.Context) ([]RuleRuntimeRecord, error)
	SaveRuleRuntime(ctx context.Context, rec *RuleRuntimeRecord) error
	DeleteRuleRuntime(ctx context.Context, key string) error
}
