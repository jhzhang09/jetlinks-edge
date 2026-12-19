package core

import (
	"context"
	"encoding/json"
	"time"

	"go.uber.org/zap"
)

// recordHistory 按最小间隔写入本地采样，并偶尔清理过期行。
// 历史默认关闭。开启后也不在采集事务里写库，SQLite 只有一条连接。
func (r *Runner) recordHistory(groupID string, values []TagValue, now time.Time) {
	if r == nil || !r.historyEnabled || r.historyInterval <= 0 || groupID == "" {
		return
	}
	store, ok := r.store.(HistoryStore)
	if !ok || store == nil {
		return
	}
	rows := make([]HistorySample, 0, len(values))
	r.historyMu.Lock()
	if r.lastHistory == nil {
		r.lastHistory = map[string]time.Time{}
	}
	for _, value := range values {
		if value.TagID == "" {
			continue
		}
		if last, exists := r.lastHistory[value.TagID]; exists && now.Sub(last) < r.historyInterval {
			continue
		}
		r.lastHistory[value.TagID] = now
		encoded, err := json.Marshal(value.Value)
		if err != nil {
			encoded = []byte("null")
		}
		errText := value.Error
		if len(errText) > 500 {
			errText = errText[:500]
		}
		rows = append(rows, HistorySample{
			GroupID:   groupID,
			TagID:     value.TagID,
			Name:      value.Name,
			ValueJSON: string(encoded),
			Quality:   string(value.Quality),
			Error:     errText,
			SampledAt: now,
		})
	}
	prune := false
	var before time.Time
	if r.historyRetention > 0 && (r.lastPrune.IsZero() || now.Sub(r.lastPrune) >= 10*time.Minute) {
		r.lastPrune = now
		prune = true
		before = now.Add(-r.historyRetention)
	}
	r.historyMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if len(rows) > 0 {
		if err := store.InsertHistory(ctx, rows); err != nil {
			zap.L().Warn("insert history samples failed", zap.String("groupId", groupID), zap.Error(err))
		}
	}
	if prune {
		if err := store.PruneHistory(ctx, before); err != nil {
			zap.L().Warn("prune history samples failed", zap.Error(err))
		}
	}
}
