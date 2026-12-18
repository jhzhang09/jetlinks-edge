package core

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// RuleCondition 定义单条点位判断条件。
type RuleCondition struct {
	TagName   string      `json:"tagName"`
	Operator  string      `json:"operator"` // gt, gte, lt, lte, eq, neq, bad_quality
	Threshold interface{} `json:"threshold,omitempty"`
}

// RuleAction 定义规则命中后执行的本地联动动作。
type RuleAction struct {
	Type          string      `json:"type"` // raise_alarm, write_tag, log
	Severity      string      `json:"severity,omitempty"`
	Message       string      `json:"message,omitempty"`
	TargetGroupID string      `json:"targetGroupId,omitempty"`
	TargetTagID   string      `json:"targetTagId,omitempty"`
	TargetTagName string      `json:"targetTagName,omitempty"`
	Value         interface{} `json:"value,omitempty"`
}

// EdgeRule 表示存储在网关本地的边缘联动规则。
type EdgeRule struct {
	ID          string          `json:"id" gorm:"primaryKey;type:varchar(64)"`
	Name        string          `json:"name" gorm:"type:varchar(128)"`
	Description string          `json:"description" gorm:"type:varchar(512)"`
	Enabled     bool            `json:"enabled" gorm:"default:true"`
	GroupID     string          `json:"groupId" gorm:"type:varchar(64);index"` // 空表示匹配任意采集组
	Conditions  []RuleCondition `json:"conditions" gorm:"column:conditions_json;serializer:json"`
	Logic       string          `json:"logic" gorm:"type:varchar(8);default:and"` // and / or
	DurationMs  int             `json:"durationMs"`                             // 条件持续命中时长(ms)
	CooldownMs  int             `json:"cooldownMs"`                             // 触发冷却周期(ms)
	Actions     []RuleAction    `json:"actions" gorm:"column:actions_json;serializer:json"`
	CreatedAt   time.Time       `json:"createdAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
}

// RuleStore 定义边缘规则持久化仓储。
type RuleStore interface {
	ListRules(ctx context.Context) ([]EdgeRule, error)
	GetRule(ctx context.Context, id string) (*EdgeRule, error)
	SaveRule(ctx context.Context, r *EdgeRule) error
	DeleteRule(ctx context.Context, id string) error
}

// ConditionEvalResult 返回试运行单条条件的评估结果。
type ConditionEvalResult struct {
	TagName   string      `json:"tagName"`
	Operator  string      `json:"operator"`
	Threshold interface{} `json:"threshold,omitempty"`
	Actual    interface{} `json:"actual,omitempty"`
	Quality   Quality     `json:"quality,omitempty"`
	Matched   bool        `json:"matched"`
}

type ruleRuntimeKey struct {
	ruleID  string
	groupID string
}

type ruleRuntimeState struct {
	pendingSince time.Time
	lastFired    time.Time
	activeAlarm  bool
}

// RuleEngine 在边缘本地消费 EventBus 采集样本，执行规则计算与设备联动动作。
type RuleEngine struct {
	store    RuleStore
	runner   *Runner
	alarms   *AlarmManager
	bus      *EventBus
	mu       sync.RWMutex
	rules    []EdgeRule
	states   map[ruleRuntimeKey]*ruleRuntimeState
	unsub     func()
	wg        sync.WaitGroup
	ctx       context.Context
	cancel    context.CancelFunc
	triggered uint64
}

// NewRuleEngine 构造本地规则引擎。
func NewRuleEngine(store RuleStore, runner *Runner, alarms *AlarmManager, bus *EventBus) *RuleEngine {
	return &RuleEngine{
		store:  store,
		runner: runner,
		alarms: alarms,
		bus:    bus,
		states: make(map[ruleRuntimeKey]*ruleRuntimeState),
	}
}

// Start 加载所有规则并订阅采集数据流。
func (e *RuleEngine) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := e.Reload(ctx); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	e.mu.Lock()
	e.ctx = runCtx
	e.cancel = cancel
	if e.bus != nil {
		ch, unsub := e.bus.Subscribe("group/data/#", 256)
		e.unsub = unsub
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			for {
				select {
				case <-runCtx.Done():
					return
				case evt, ok := <-ch:
					if !ok {
						return
					}
					if batch, ok := evt.Payload.(SampleBatch); ok {
						e.evaluateBatch(runCtx, batch)
					}
				}
			}
		}()
	}
	e.mu.Unlock()
	return nil
}

// Stop 注销事件监听并停止规则评估。
func (e *RuleEngine) Stop() {
	e.mu.Lock()
	unsub := e.unsub
	e.unsub = nil
	cancel := e.cancel
	e.cancel = nil
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if unsub != nil {
		unsub()
	}
	e.wg.Wait()
}

// Reload 从持久化仓储全量刷新启用中的边缘规则。
func (e *RuleEngine) Reload(ctx context.Context) error {
	if e.store == nil {
		return nil
	}
	list, err := e.store.ListRules(ctx)
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.rules = list
	// 清理已移除或禁用的规则状态。
	activeIDs := make(map[string]bool, len(list))
	for _, r := range list {
		if r.Enabled {
			activeIDs[r.ID] = true
		}
	}
	for k := range e.states {
		if !activeIDs[k.ruleID] {
			delete(e.states, k)
		}
	}
	e.mu.Unlock()
	return nil
}

// EnabledCount 返回已启用的规则数量。
func (e *RuleEngine) EnabledCount() int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	var n int
	for _, r := range e.rules {
		if r.Enabled {
			n++
		}
	}
	return n
}

func (e *RuleEngine) evaluateBatch(ctx context.Context, batch SampleBatch) {
	byName := make(map[string]TagValue, len(batch.Values))
	for _, v := range batch.Values {
		byName[v.Name] = v
	}

	e.mu.RLock()
	rulesCopy := make([]EdgeRule, len(e.rules))
	copy(rulesCopy, e.rules)
	e.mu.RUnlock()

	now := batch.Timestamp
	if now.IsZero() {
		now = time.Now()
	}

	for _, rule := range rulesCopy {
		if !rule.Enabled {
			continue
		}
		if rule.GroupID != "" && rule.GroupID != batch.GroupID {
			continue
		}
		matched, _ := EvaluateRuleConditions(rule, byName)
		key := ruleRuntimeKey{ruleID: rule.ID, groupID: batch.GroupID}

		e.mu.Lock()
		st, ok := e.states[key]
		if !ok {
			st = &ruleRuntimeState{}
			e.states[key] = st
		}

		if !matched {
			st.pendingSince = time.Time{}
			wasAlarm := st.activeAlarm
			st.activeAlarm = false
			e.mu.Unlock()
			if wasAlarm && e.alarms != nil {
				_ = e.alarms.ResolveByKey(ctx, fmt.Sprintf("rule:%s:%s", rule.ID, batch.GroupID))
			}
			continue
		}

		if st.pendingSince.IsZero() {
			st.pendingSince = now
		}
		if rule.DurationMs > 0 && now.Sub(st.pendingSince) < time.Duration(rule.DurationMs)*time.Millisecond {
			e.mu.Unlock()
			continue
		}
		if rule.CooldownMs > 0 && !st.lastFired.IsZero() && now.Sub(st.lastFired) < time.Duration(rule.CooldownMs)*time.Millisecond {
			e.mu.Unlock()
			continue
		}
		st.lastFired = now
		e.triggered++
		e.mu.Unlock()

		e.executeActions(ctx, rule, batch, byName, key)
	}
}

func (e *RuleEngine) executeActions(ctx context.Context, rule EdgeRule, batch SampleBatch, byName map[string]TagValue, key ruleRuntimeKey) {
	for _, action := range rule.Actions {
		switch strings.ToLower(strings.TrimSpace(action.Type)) {
		case "raise_alarm":
			if e.alarms == nil {
				continue
			}
			msg := action.Message
			if msg == "" {
				msg = fmt.Sprintf("rule %s triggered on group %s", rule.Name, batch.GroupName)
			}
			sev := action.Severity
			if sev == "" {
				sev = AlarmSeverityWarning
			}
			_, err := e.alarms.Raise(ctx, AlarmRecord{
				DedupeKey:  fmt.Sprintf("rule:%s:%s", rule.ID, batch.GroupID),
				SourceType: "rule",
				SourceID:   batch.GroupID,
				SourceName: batch.GroupName,
				RuleID:     rule.ID,
				Severity:   sev,
				Message:    msg,
				Details: map[string]interface{}{
					"ruleName": rule.Name,
					"groupId":  batch.GroupID,
				},
			})
			if err == nil {
				e.mu.Lock()
				if st, exists := e.states[key]; exists {
					st.activeAlarm = true
				}
				e.mu.Unlock()
			}

		case "write_tag":
			if e.runner == nil {
				continue
			}
			targetGroupID := action.TargetGroupID
			if targetGroupID == "" {
				targetGroupID = batch.GroupID
			}
			targetTagID := action.TargetTagID
			if targetTagID == "" && action.TargetTagName != "" {
				if targetGroupID == batch.GroupID {
					if tv, ok := byName[action.TargetTagName]; ok {
						targetTagID = tv.TagID
					}
				}
				if targetTagID == "" && e.runner.Store() != nil {
					if tags, err := e.runner.Store().ListTagsByGroup(ctx, targetGroupID); err == nil {
						for _, t := range tags {
							if t.Name == action.TargetTagName {
								targetTagID = t.ID
								break
							}
						}
					}
				}
			}
			if targetTagID == "" {
				zap.L().Warn("rule write_tag skipped: unresolved targetTagId", zap.String("ruleId", rule.ID))
				continue
			}
			if err := e.runner.WriteTag(ctx, targetGroupID, targetTagID, action.Value); err != nil {
				zap.L().Warn("rule write_tag failed",
					zap.String("ruleId", rule.ID),
					zap.String("targetGroupId", targetGroupID),
					zap.String("targetTagId", targetTagID),
					zap.Error(err))
			}

		case "log":
			zap.L().Info("edge rule triggered",
				zap.String("ruleId", rule.ID),
				zap.String("ruleName", rule.Name),
				zap.String("groupId", batch.GroupID),
				zap.String("message", action.Message))
		}
	}
}

// EvaluateRuleConditions 对给定点位快照同步评估规则条件组（支持 dry-run 测试）。
func EvaluateRuleConditions(rule EdgeRule, byName map[string]TagValue) (bool, []ConditionEvalResult) {
	results := make([]ConditionEvalResult, 0, len(rule.Conditions))
	if len(rule.Conditions) == 0 {
		return false, results
	}
	isOr := strings.EqualFold(strings.TrimSpace(rule.Logic), "or")
	matchedAny := false
	matchedAll := true

	for _, cond := range rule.Conditions {
		tv, exists := byName[cond.TagName]
		matched := false
		if exists {
			matched = evalSingleCondition(cond, tv)
		}
		results = append(results, ConditionEvalResult{
			TagName:   cond.TagName,
			Operator:  cond.Operator,
			Threshold: cond.Threshold,
			Actual:    tv.Value,
			Quality:   tv.Quality,
			Matched:   matched,
		})
		if matched {
			matchedAny = true
		} else {
			matchedAll = false
		}
	}
	if isOr {
		return matchedAny, results
	}
	return matchedAll, results
}

func evalSingleCondition(cond RuleCondition, tv TagValue) bool {
	op := strings.ToLower(strings.TrimSpace(cond.Operator))
	if op == "bad_quality" {
		return tv.Quality != QualityGood
	}
	if tv.Quality != QualityGood {
		return false
	}
	actualNum, aNum := asFloat64(tv.Value)
	threshNum, tNum := asFloat64(cond.Threshold)
	switch op {
	case "gt":
		return aNum && tNum && actualNum > threshNum
	case "gte":
		return aNum && tNum && actualNum >= threshNum
	case "lt":
		return aNum && tNum && actualNum < threshNum
	case "lte":
		return aNum && tNum && actualNum <= threshNum
	case "eq":
		if aNum && tNum {
			return actualNum == threshNum
		}
		return fmt.Sprint(tv.Value) == fmt.Sprint(cond.Threshold)
	case "neq":
		if aNum && tNum {
			return actualNum != threshNum
		}
		return fmt.Sprint(tv.Value) != fmt.Sprint(cond.Threshold)
	default:
		return false
	}
}
