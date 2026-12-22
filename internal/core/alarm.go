package core

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"
)

const (
	AlarmSeverityCritical = "critical"
	AlarmSeverityWarning  = "warning"
	AlarmSeverityInfo     = "info"

	AlarmStatusActive       = "active"
	AlarmStatusAcknowledged = "acknowledged"
	AlarmStatusResolved     = "resolved"
)

// AlarmRecord 表示持久化的边缘告警事件记录。
type AlarmRecord struct {
	ID          string                 `json:"id" gorm:"primaryKey;type:varchar(64)"`
	DedupeKey   string                 `json:"dedupeKey" gorm:"index;type:varchar(256)"`
	SourceType  string                 `json:"sourceType" gorm:"type:varchar(32);index"` // connection, group, north, rule, tag
	SourceID    string                 `json:"sourceId" gorm:"type:varchar(64);index"`
	SourceName  string                 `json:"sourceName" gorm:"type:varchar(128)"`
	RuleID      string                 `json:"ruleId,omitempty" gorm:"type:varchar(64);index"`
	Severity    string                 `json:"severity" gorm:"type:varchar(16);index"` // critical, warning, info
	Status      string                 `json:"status" gorm:"type:varchar(16);index"`   // active, acknowledged, resolved
	Message     string                 `json:"message" gorm:"type:varchar(512)"`
	Details     map[string]interface{} `json:"details,omitempty" gorm:"column:details_json;serializer:json"`
	Count       int64                  `json:"count"`
	FirstSeenAt time.Time              `json:"firstSeenAt"`
	LastSeenAt  time.Time              `json:"lastSeenAt" gorm:"index"`
	AckedAt     *time.Time             `json:"ackedAt,omitempty"`
	AckedBy     string                 `json:"ackedBy,omitempty" gorm:"type:varchar(64)"`
	ResolvedAt  *time.Time             `json:"resolvedAt,omitempty"`
}

// AlarmFilter 定义告警历史检索条件。
type AlarmFilter struct {
	Status     string
	Severity   string
	SourceType string
	Limit      int
	Offset     int
}

// AlarmStore 定义告警历史持久化接口。
type AlarmStore interface {
	ListAlarms(ctx context.Context, filter AlarmFilter) ([]AlarmRecord, int64, error)
	// ListOpenDedupeKeys 返回全部未关闭告警的去重键，不受 ListAlarms 的 500 条上限约束。
	ListOpenDedupeKeys(ctx context.Context) ([]string, error)
	GetAlarm(ctx context.Context, id string) (*AlarmRecord, error)
	UpsertActiveAlarm(ctx context.Context, rec *AlarmRecord) (*AlarmRecord, bool, error)
	ResolveAlarmByKey(ctx context.Context, dedupeKey string) (*AlarmRecord, error)
	AckAlarm(ctx context.Context, id, user string) (*AlarmRecord, error)
	ResolveAlarm(ctx context.Context, id string) (*AlarmRecord, error)
	PruneAlarms(ctx context.Context, before time.Time) (int64, error)
}

// AlarmManager 订阅采集数据与规则告警事件，负责去重、持久化及自愈关闭。
type AlarmManager struct {
	store AlarmStore
	bus   *EventBus

	mu            sync.Mutex
	activeKeys    map[string]struct{}
	retention     time.Duration
	pruneInterval time.Duration
	unsubs        []func()
	wg            sync.WaitGroup
	ctx           context.Context
	cancel        context.CancelFunc
}

// NewAlarmManager 创建告警管理器。
func NewAlarmManager(store AlarmStore, bus *EventBus) *AlarmManager {
	return &AlarmManager{
		store:         store,
		bus:           bus,
		activeKeys:    make(map[string]struct{}),
		pruneInterval: time.Hour,
	}
}

// SetRetention 设置已解决历史告警保留时长（0 表示不自动清理）。
func (m *AlarmManager) SetRetention(retention time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.retention = retention
	m.mu.Unlock()
}

// SetPruneInterval 设置已解决历史告警清理周期（<= 0 时保持默认 1 小时）。
func (m *AlarmManager) SetPruneInterval(interval time.Duration) {
	if m == nil || interval <= 0 {
		return
	}
	m.mu.Lock()
	m.pruneInterval = interval
	m.mu.Unlock()
}

func (m *AlarmManager) pruneOnce(ctx context.Context) {
	m.mu.Lock()
	retention := m.retention
	store := m.store
	m.mu.Unlock()
	if store == nil || retention <= 0 {
		return
	}
	before := time.Now().Add(-retention)
	pruned, err := store.PruneAlarms(ctx, before)
	if err != nil {
		zap.L().Warn("prune resolved alarms failed", zap.Error(err))
		return
	}
	if pruned > 0 {
		zap.L().Info("pruned resolved alarms", zap.Int64("count", pruned), zap.Time("before", before))
	}
}

// Start 订阅 EventBus 实时监控点位质量和告警触发。
func (m *AlarmManager) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.ctx = runCtx
	m.cancel = cancel

	// 预热全部未关闭告警键。不能走 ListAlarms：那条查询最多返回 500 条，多出来的告警重启后不会自动复归。
	if m.store != nil {
		keys, err := m.store.ListOpenDedupeKeys(runCtx)
		if err != nil {
			zap.L().Error("load open alarm dedupe keys failed", zap.Error(err))
		} else {
			for _, key := range keys {
				if key != "" {
					m.activeKeys[key] = struct{}{}
				}
			}
		}
	}

	if m.store != nil && m.retention > 0 {
		interval := m.pruneInterval
		if interval <= 0 {
			interval = time.Hour
		}
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			m.pruneOnce(runCtx)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-runCtx.Done():
					return
				case <-ticker.C:
					m.pruneOnce(runCtx)
				}
			}
		}()
	}

	if m.bus != nil {
		dataCh, unsubData := m.bus.Subscribe("group/data/#", 256)
		trigCh, unsubTrig := m.bus.Subscribe("alarm/trigger", 256)
		m.unsubs = append(m.unsubs, unsubData, unsubTrig)

		m.wg.Add(2)
		go func() {
			defer m.wg.Done()
			for {
				select {
				case <-runCtx.Done():
					return
				case evt, ok := <-dataCh:
					if !ok {
						return
					}
					if batch, ok := evt.Payload.(SampleBatch); ok {
						m.handleSampleBatch(runCtx, batch)
					}
				}
			}
		}()
		go func() {
			defer m.wg.Done()
			for {
				select {
				case <-runCtx.Done():
					return
				case evt, ok := <-trigCh:
					if !ok {
						return
					}
					if rec, ok := evt.Payload.(AlarmRecord); ok {
						if _, err := m.Raise(runCtx, rec); err != nil {
							zap.L().Warn("raise triggered alarm failed", zap.Error(err))
						}
					}
				}
			}
		}()
	}
	m.mu.Unlock()
	return nil
}

// Stop 停止事件监听并等待异步任务退出。
func (m *AlarmManager) Stop() {
	m.mu.Lock()
	for _, unsub := range m.unsubs {
		if unsub != nil {
			unsub()
		}
	}
	m.unsubs = nil
	cancel := m.cancel
	m.cancel = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

func (m *AlarmManager) handleSampleBatch(ctx context.Context, batch SampleBatch) {
	for _, tv := range batch.Values {
		key := fmt.Sprintf("tag:%s:%s", batch.GroupID, tv.TagID)
		if tv.Quality != QualityGood {
			msg := tv.Error
			if msg == "" {
				msg = fmt.Sprintf("tag %s quality %s", tv.Name, tv.Quality)
			}
			_, _ = m.Raise(ctx, AlarmRecord{
				DedupeKey:  key,
				SourceType: "tag",
				SourceID:   batch.GroupID + ":" + tv.TagID,
				SourceName: batch.GroupName + "/" + tv.Name,
				Severity:   AlarmSeverityWarning,
				Message:    msg,
				Details: map[string]interface{}{
					"groupId": batch.GroupID,
					"tagId":   tv.TagID,
					"tagName": tv.Name,
					"quality": tv.Quality,
				},
			})
			continue
		}

		m.mu.Lock()
		_, wasActive := m.activeKeys[key]
		m.mu.Unlock()
		if wasActive {
			_ = m.ResolveByKey(ctx, key)
		}
	}
}

// Raise 新增或合并活跃告警并向 EventBus 发布 alarm/raised。
func (m *AlarmManager) Raise(ctx context.Context, rec AlarmRecord) (*AlarmRecord, error) {
	if m.store == nil {
		return &rec, nil
	}
	if rec.Severity == "" {
		rec.Severity = AlarmSeverityWarning
	}
	if rec.DedupeKey == "" {
		rec.DedupeKey = fmt.Sprintf("%s:%s:%s", rec.SourceType, rec.SourceID, rec.RuleID)
	}
	saved, created, err := m.store.UpsertActiveAlarm(ctx, &rec)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.activeKeys[saved.DedupeKey] = struct{}{}
	m.mu.Unlock()

	if m.bus != nil && (created || saved.Count == 1) {
		m.bus.Publish("alarm/raised", Event{
			Topic: "alarm/raised",
			Payload: map[string]interface{}{
				"alarm": saved,
			},
			Timestamp: time.Now(),
		})
	}
	return saved, nil
}

// OpenDedupeKeys 返回当前已加载的未关闭告警去重键副本。
func (m *AlarmManager) OpenDedupeKeys() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.activeKeys))
	for key := range m.activeKeys {
		out = append(out, key)
	}
	return out
}

// ResolveByKey 按去重键自动关闭活跃告警并发布 alarm/resolved。
func (m *AlarmManager) ResolveByKey(ctx context.Context, dedupeKey string) error {
	if m.store == nil || dedupeKey == "" {
		return nil
	}
	resolved, err := m.store.ResolveAlarmByKey(ctx, dedupeKey)
	if err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.activeKeys, dedupeKey)
	m.mu.Unlock()
	if resolved != nil && m.bus != nil {
		m.bus.Publish("alarm/resolved", Event{
			Topic: "alarm/resolved",
			Payload: map[string]interface{}{
				"alarm": resolved,
			},
			Timestamp: time.Now(),
		})
	}
	return nil
}

// Ack 确认告警。
func (m *AlarmManager) Ack(ctx context.Context, id, user string) (*AlarmRecord, error) {
	if m.store == nil {
		return nil, nil
	}
	return m.store.AckAlarm(ctx, id, user)
}

// Resolve 手动解决告警并释放去重键。
func (m *AlarmManager) Resolve(ctx context.Context, id string) (*AlarmRecord, error) {
	if m.store == nil {
		return nil, nil
	}
	rec, err := m.store.ResolveAlarm(ctx, id)
	if err != nil {
		return nil, err
	}
	if rec != nil {
		m.mu.Lock()
		delete(m.activeKeys, rec.DedupeKey)
		m.mu.Unlock()
		if m.bus != nil {
			m.bus.Publish("alarm/resolved", Event{
				Topic:     "alarm/resolved",
				Payload:   map[string]interface{}{"alarm": rec},
				Timestamp: time.Now(),
			})
		}
	}
	return rec, nil
}

// List 查询告警历史。
func (m *AlarmManager) List(ctx context.Context, filter AlarmFilter) ([]AlarmRecord, int64, error) {
	if m.store == nil {
		return []AlarmRecord{}, 0, nil
	}
	return m.store.ListAlarms(ctx, filter)
}

// ActiveCount 返回当前处于 active 状态的告警总数。
func (m *AlarmManager) ActiveCount(ctx context.Context) int64 {
	if m.store == nil {
		return 0
	}
	_, total, err := m.store.ListAlarms(ctx, AlarmFilter{Status: AlarmStatusActive, Limit: 1})
	if err != nil {
		return 0
	}
	return total
}
