package core

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// RuleCondition 定义单条点位判断条件。
type RuleCondition struct {
	TagName   string      `json:"tagName"`
	Operator  string      `json:"operator"` // gt, gte, lt, lte, eq, neq, between, outside, contains, changed, delta_gt, bad_quality
	Threshold interface{} `json:"threshold,omitempty"`
}

// RuleAction 定义规则命中后执行的本地联动动作。
type RuleAction struct {
	Type          string      `json:"type"` // raise_alarm, write_tag, emit_event, log
	Severity      string      `json:"severity,omitempty"`
	EventID       string      `json:"eventId,omitempty"`
	Message       string      `json:"message,omitempty"`
	TargetGroupID string      `json:"targetGroupId,omitempty"`
	TargetTagID   string      `json:"targetTagId,omitempty"`
	TargetTagName string      `json:"targetTagName,omitempty"`
	Value         interface{} `json:"value,omitempty"`
	PulseMs       int         `json:"pulseMs,omitempty"`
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
	DurationMs  int             `json:"durationMs"`                               // 条件持续命中时长(ms)
	CooldownMs  int             `json:"cooldownMs"`                               // 触发冷却周期(ms)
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

// RuleRuntimeSnapshot 描述某条规则在特定采集组上的运行态快照。
type RuleRuntimeSnapshot struct {
	RuleID       string     `json:"ruleId"`
	GroupID      string     `json:"groupId"`
	PendingSince *time.Time `json:"pendingSince,omitempty"`
	LastFired    *time.Time `json:"lastFired,omitempty"`
	ActiveAlarm  bool       `json:"activeAlarm"`
	TriggerCount uint64     `json:"triggerCount"`
}

type ruleRuntimeKey struct {
	ruleID  string
	groupID string
}

type ruleRuntimeState struct {
	pendingSince time.Time
	lastFired    time.Time
	activeAlarm  bool
	triggerCount uint64
}

// RuleEngine 在边缘本地消费 EventBus 采集样本，执行规则计算与设备联动动作。
type RuleEngine struct {
	store      RuleStore
	runner     *Runner
	alarms     *AlarmManager
	bus        *EventBus
	mu         sync.RWMutex
	rules      []EdgeRule
	states     map[ruleRuntimeKey]*ruleRuntimeState
	prevValues map[ruleRuntimeKey]map[string]TagValue
	unsub      func()
	wg         sync.WaitGroup
	ctx        context.Context
	cancel     context.CancelFunc
	triggered  uint64
}

// NewRuleEngine 构造本地规则引擎。
func NewRuleEngine(store RuleStore, runner *Runner, alarms *AlarmManager, bus *EventBus) *RuleEngine {
	return &RuleEngine{
		store:      store,
		runner:     runner,
		alarms:     alarms,
		bus:        bus,
		states:     make(map[ruleRuntimeKey]*ruleRuntimeState),
		prevValues: make(map[ruleRuntimeKey]map[string]TagValue),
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
	e.loadRuntimes(ctx)
	e.hydrateActiveAlarms()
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
	// 已移除或禁用的规则如果还有内存中的活动告警，先记下去重键，解锁后再复归。
	activeIDs := make(map[string]bool, len(list))
	for _, r := range list {
		if r.Enabled {
			activeIDs[r.ID] = true
		}
	}
	resolveKeys := make([]string, 0)
	removed := make([]ruleRuntimeKey, 0)
	for k, st := range e.states {
		if activeIDs[k.ruleID] {
			continue
		}
		if st != nil && st.activeAlarm {
			resolveKeys = append(resolveKeys, ruleDedupeKey(k.ruleID, k.groupID))
		}
		removed = append(removed, k)
		delete(e.states, k)
		delete(e.prevValues, k)
	}
	e.mu.Unlock()
	for _, key := range removed {
		e.deleteRuntime(key)
	}
	if e.alarms != nil {
		for _, key := range e.alarms.OpenDedupeKeys() {
			ruleID, _, ok := parseRuleDedupeKey(key)
			if !ok || activeIDs[ruleID] {
				continue
			}
			resolveKeys = append(resolveKeys, key)
		}
		seen := make(map[string]struct{}, len(resolveKeys))
		for _, key := range resolveKeys {
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			if err := e.alarms.ResolveByKey(ctx, key); err != nil {
				zap.L().Warn("resolve removed rule alarm failed",
					zap.String("dedupeKey", key),
					zap.Error(err))
			}
		}
	}
	return nil
}

// hydrateActiveAlarms 把仍然启用的规则告警标回内存，这样重启后质量恢复时能复归。
func (e *RuleEngine) hydrateActiveAlarms() {
	if e == nil || e.alarms == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	enabled := make(map[string]struct{})
	for _, rule := range e.rules {
		if rule.Enabled {
			enabled[rule.ID] = struct{}{}
		}
	}
	openKeys := map[string]struct{}{}
	for _, key := range e.alarms.OpenDedupeKeys() {
		openKeys[key] = struct{}{}
		ruleID, groupID, ok := parseRuleDedupeKey(key)
		if !ok {
			continue
		}
		if _, on := enabled[ruleID]; !on {
			continue
		}
		rk := ruleRuntimeKey{ruleID: ruleID, groupID: groupID}
		st := e.states[rk]
		if st == nil {
			st = &ruleRuntimeState{}
			e.states[rk] = st
		}
		st.activeAlarm = true
	}
	for key, st := range e.states {
		if st == nil || !st.activeAlarm {
			continue
		}
		if _, open := openKeys[ruleDedupeKey(key.ruleID, key.groupID)]; !open {
			st.activeAlarm = false
		}
	}
}

func ruleDedupeKey(ruleID, groupID string) string {
	return "rule:" + ruleID + ":" + groupID
}

func runtimeRecordKey(ruleID, groupID string) string {
	return ruleID + ":" + groupID
}

func (e *RuleEngine) loadRuntimes(ctx context.Context) {
	store, ok := e.store.(RuleRuntimeStore)
	if !ok || store == nil {
		return
	}
	rows, err := store.ListRuleRuntimes(ctx)
	if err != nil {
		zap.L().Warn("load rule runtime failed", zap.Error(err))
		return
	}
	e.mu.Lock()
	enabled := make(map[string]struct{}, len(e.rules))
	for _, rule := range e.rules {
		if rule.Enabled {
			enabled[rule.ID] = struct{}{}
		}
	}
	stale := make([]string, 0)
	for _, row := range rows {
		if _, on := enabled[row.RuleID]; !on {
			stale = append(stale, row.Key)
			continue
		}
		e.states[ruleRuntimeKey{ruleID: row.RuleID, groupID: row.GroupID}] = &ruleRuntimeState{
			pendingSince: row.PendingSince,
			lastFired:    row.LastFired,
			activeAlarm:  row.ActiveAlarm,
		}
	}
	e.mu.Unlock()
	for _, key := range stale {
		if err := store.DeleteRuleRuntime(ctx, key); err != nil {
			zap.L().Warn("delete stale rule runtime failed", zap.String("key", key), zap.Error(err))
		}
	}
}

func (e *RuleEngine) persistRuntime(key ruleRuntimeKey, st ruleRuntimeState) {
	store, ok := e.store.(RuleRuntimeStore)
	if !ok || store == nil {
		return
	}
	recordKey := runtimeRecordKey(key.ruleID, key.groupID)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if st.pendingSince.IsZero() && st.lastFired.IsZero() && !st.activeAlarm {
		if err := store.DeleteRuleRuntime(ctx, recordKey); err != nil {
			zap.L().Warn("delete rule runtime failed", zap.String("key", recordKey), zap.Error(err))
		}
		return
	}
	if err := store.SaveRuleRuntime(ctx, &RuleRuntimeRecord{
		Key:          recordKey,
		RuleID:       key.ruleID,
		GroupID:      key.groupID,
		PendingSince: st.pendingSince,
		LastFired:    st.lastFired,
		ActiveAlarm:  st.activeAlarm,
	}); err != nil {
		zap.L().Warn("save rule runtime failed", zap.String("key", recordKey), zap.Error(err))
	}
}

func (e *RuleEngine) deleteRuntime(key ruleRuntimeKey) {
	store, ok := e.store.(RuleRuntimeStore)
	if !ok || store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := store.DeleteRuleRuntime(ctx, runtimeRecordKey(key.ruleID, key.groupID)); err != nil {
		zap.L().Warn("delete rule runtime failed", zap.String("ruleId", key.ruleID), zap.Error(err))
	}
}

func parseRuleDedupeKey(key string) (ruleID, groupID string, ok bool) {
	rest, found := strings.CutPrefix(key, "rule:")
	if !found {
		return "", "", false
	}
	ruleID, groupID, ok = strings.Cut(rest, ":")
	if !ok || ruleID == "" || groupID == "" {
		return "", "", false
	}
	return ruleID, groupID, true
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

// TriggeredTotal 返回规则引擎启动以来累计触发次数。
func (e *RuleEngine) TriggeredTotal() uint64 {
	if e == nil {
		return 0
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.triggered
}

// RuntimeSnapshots 返回所有规则在各个采集组上的当前运行态快照。
func (e *RuleEngine) RuntimeSnapshots() []RuleRuntimeSnapshot {
	if e == nil {
		return []RuleRuntimeSnapshot{}
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]RuleRuntimeSnapshot, 0, len(e.states))
	for k, st := range e.states {
		if st == nil {
			continue
		}
		snap := RuleRuntimeSnapshot{
			RuleID:       k.ruleID,
			GroupID:      k.groupID,
			ActiveAlarm:  st.activeAlarm,
			TriggerCount: st.triggerCount,
		}
		if !st.pendingSince.IsZero() {
			t := st.pendingSince
			snap.PendingSince = &t
		}
		if !st.lastFired.IsZero() {
			t := st.lastFired
			snap.LastFired = &t
		}
		out = append(out, snap)
	}
	return out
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
		key := ruleRuntimeKey{ruleID: rule.ID, groupID: batch.GroupID}

		e.mu.Lock()
		prevCopy := cloneTagValueMap(e.prevValues[key])
		e.mu.Unlock()

		matched, unknown, _ := EvaluateRuleConditionsWithPrev(rule, byName, prevCopy)

		e.mu.Lock()
		// 更新上一帧好质量点位值，供 changed / delta_gt 使用。
		if e.prevValues[key] == nil {
			e.prevValues[key] = make(map[string]TagValue, len(byName))
		}
		for name, tv := range byName {
			if tv.Quality == QualityGood {
				e.prevValues[key][name] = tv
			}
		}

		st, ok := e.states[key]
		if !ok {
			st = &ruleRuntimeState{}
			e.states[key] = st
		}

		// 坏质量或暂时算不出来时，不重新计时，也不把已经触发的告警复归。
		if unknown {
			e.mu.Unlock()
			continue
		}

		if !matched {
			changed := !st.pendingSince.IsZero() || st.activeAlarm
			st.pendingSince = time.Time{}
			wasAlarm := st.activeAlarm
			st.activeAlarm = false
			snap := *st
			e.mu.Unlock()
			if changed {
				e.persistRuntime(key, snap)
			}
			if wasAlarm && e.alarms != nil {
				_ = e.alarms.ResolveByKey(ctx, ruleDedupeKey(rule.ID, batch.GroupID))
			}
			continue
		}

		startedPending := false
		if st.pendingSince.IsZero() {
			st.pendingSince = now
			startedPending = true
		}
		if rule.DurationMs > 0 && now.Sub(st.pendingSince) < time.Duration(rule.DurationMs)*time.Millisecond {
			snap := *st
			e.mu.Unlock()
			if startedPending {
				e.persistRuntime(key, snap)
			}
			continue
		}
		if rule.CooldownMs > 0 && !st.lastFired.IsZero() && now.Sub(st.lastFired) < time.Duration(rule.CooldownMs)*time.Millisecond {
			snap := *st
			e.mu.Unlock()
			if startedPending {
				e.persistRuntime(key, snap)
			}
			continue
		}
		st.lastFired = now
		st.triggerCount++
		snap := *st
		e.triggered++
		e.mu.Unlock()
		e.persistRuntime(key, snap)

		e.executeActions(ctx, rule, batch, byName, key)
	}
}

func cloneTagValueMap(src map[string]TagValue) map[string]TagValue {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]TagValue, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// renderRuleMessage 渲染告警/事件/日志消息模板变量：
// {{rule}}, {{ruleId}}, {{group}}, {{groupId}}, {{timestamp}}, {{tag.<name>}}。
func renderRuleMessage(tmpl string, rule EdgeRule, batch SampleBatch, byName map[string]TagValue) string {
	if tmpl == "" {
		return ""
	}
	ts := batch.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	replacer := strings.NewReplacer(
		"{{rule}}", rule.Name,
		"{{ruleId}}", rule.ID,
		"{{group}}", batch.GroupName,
		"{{groupId}}", batch.GroupID,
		"{{timestamp}}", ts.UTC().Format(time.RFC3339),
	)
	out := replacer.Replace(tmpl)
	for name, tv := range byName {
		placeholder := "{{tag." + name + "}}"
		if strings.Contains(out, placeholder) {
			out = strings.ReplaceAll(out, placeholder, fmt.Sprint(tv.Value))
		}
	}
	return out
}

func (e *RuleEngine) executeActions(ctx context.Context, rule EdgeRule, batch SampleBatch, byName map[string]TagValue, key ruleRuntimeKey) {
	for _, action := range rule.Actions {
		switch strings.ToLower(strings.TrimSpace(action.Type)) {
		case "raise_alarm":
			if e.alarms == nil {
				continue
			}
			msg := renderRuleMessage(action.Message, rule, batch, byName)
			if msg == "" {
				msg = fmt.Sprintf("rule %s triggered on group %s", rule.Name, batch.GroupName)
			}
			sev := action.Severity
			if sev == "" {
				sev = AlarmSeverityWarning
			}
			_, err := e.alarms.Raise(ctx, AlarmRecord{
				DedupeKey:  ruleDedupeKey(rule.ID, batch.GroupID),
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
				st, exists := e.states[key]
				var snap ruleRuntimeState
				if exists {
					st.activeAlarm = true
					snap = *st
				}
				e.mu.Unlock()
				if exists {
					e.persistRuntime(key, snap)
				}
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
			var writeErr error
			if action.PulseMs > 0 {
				_, writeErr = e.runner.WriteTagWithOptions(ctx, targetGroupID, targetTagID, action.Value, WriteOptions{PulseMs: action.PulseMs})
			} else {
				writeErr = e.runner.WriteTag(ctx, targetGroupID, targetTagID, action.Value)
			}
			if writeErr != nil {
				zap.L().Warn("rule write_tag failed",
					zap.String("ruleId", rule.ID),
					zap.String("targetGroupId", targetGroupID),
					zap.String("targetTagId", targetTagID),
					zap.Error(writeErr))
			}

		case "emit_event":
			if e.runner == nil {
				continue
			}
			eventID := strings.TrimSpace(action.EventID)
			if eventID == "" {
				eventID = "rule-event"
			}
			msg := renderRuleMessage(action.Message, rule, batch, byName)
			vals := make(map[string]interface{}, len(byName))
			for name, tv := range byName {
				if tv.Quality == QualityGood {
					vals[name] = tv.Value
				}
			}
			data := map[string]interface{}{
				"ruleId":    rule.ID,
				"ruleName":  rule.Name,
				"groupId":   batch.GroupID,
				"groupName": batch.GroupName,
				"message":   msg,
				"values":    vals,
			}
			e.runner.EmitGroupEvent(ctx, batch.GroupID, eventID, data)

		case "log":
			msg := renderRuleMessage(action.Message, rule, batch, byName)
			zap.L().Info("edge rule triggered",
				zap.String("ruleId", rule.ID),
				zap.String("ruleName", rule.Name),
				zap.String("groupId", batch.GroupID),
				zap.String("message", msg))
		}
	}
}

// EvaluateRuleConditions 对给定点位快照同步评估规则条件组（支持 dry-run 测试）。
func EvaluateRuleConditions(rule EdgeRule, byName map[string]TagValue) (matched bool, unknown bool, results []ConditionEvalResult) {
	return EvaluateRuleConditionsWithPrev(rule, byName, nil)
}

// EvaluateRuleConditionsWithPrev 对当前与上一帧点位快照同步评估规则条件组（支持 changed / delta_gt）。
// matched 为真表示条件成立。unknown 为真表示存在坏质量、缺少上一帧或无法比较的条件，调用方应保持原告警状态。
// AND：任一已知为假则 matched 为假；没有已知为假但存在未知时 unknown 为真；全部已知为真才 matched。
// OR：任一已知为真则 matched；没有已知为真但存在未知时 unknown；全部已知为假才是明确未命中。
func EvaluateRuleConditionsWithPrev(rule EdgeRule, byName, prevByName map[string]TagValue) (matched bool, unknown bool, results []ConditionEvalResult) {
	results = make([]ConditionEvalResult, 0, len(rule.Conditions))
	if len(rule.Conditions) == 0 {
		return false, false, results
	}
	isOr := strings.EqualFold(strings.TrimSpace(rule.Logic), "or")
	anyTrue := false
	anyFalse := false
	anyUnknown := false

	for _, cond := range rule.Conditions {
		tv, exists := byName[cond.TagName]
		var prevPtr *TagValue
		if prevByName != nil {
			if p, ok := prevByName[cond.TagName]; ok {
				cp := p
				prevPtr = &cp
			}
		}
		oneMatched := false
		oneKnown := true
		if exists {
			oneMatched, oneKnown = evalSingleCondition(cond, tv, prevPtr)
		}
		results = append(results, ConditionEvalResult{
			TagName:   cond.TagName,
			Operator:  cond.Operator,
			Threshold: cond.Threshold,
			Actual:    tv.Value,
			Quality:   tv.Quality,
			Matched:   oneKnown && oneMatched,
		})
		switch {
		case !oneKnown:
			anyUnknown = true
		case oneMatched:
			anyTrue = true
		default:
			anyFalse = true
		}
	}
	if isOr {
		if anyTrue {
			return true, false, results
		}
		if anyUnknown {
			return false, true, results
		}
		return false, false, results
	}
	if anyFalse {
		return false, false, results
	}
	if anyUnknown {
		return false, true, results
	}
	return true, false, results
}

func parseRangeThreshold(raw interface{}) (minVal, maxVal float64, ok bool) {
	switch v := raw.(type) {
	case string:
		parts := strings.Split(v, ",")
		if len(parts) != 2 {
			return 0, 0, false
		}
		lo, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		hi, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err1 != nil || err2 != nil {
			return 0, 0, false
		}
		if lo > hi {
			lo, hi = hi, lo
		}
		return lo, hi, true
	case []interface{}:
		if len(v) != 2 {
			return 0, 0, false
		}
		lo, ok1 := asFloat64(v[0])
		hi, ok2 := asFloat64(v[1])
		if !ok1 || !ok2 {
			return 0, 0, false
		}
		if lo > hi {
			lo, hi = hi, lo
		}
		return lo, hi, true
	case []float64:
		if len(v) != 2 {
			return 0, 0, false
		}
		lo, hi := v[0], v[1]
		if lo > hi {
			lo, hi = hi, lo
		}
		return lo, hi, true
	default:
		return 0, 0, false
	}
}

func evalSingleCondition(cond RuleCondition, tv TagValue, prev *TagValue) (matched bool, known bool) {
	op := strings.ToLower(strings.TrimSpace(cond.Operator))
	if op == "bad_quality" {
		return tv.Quality != QualityGood, true
	}
	// 坏质量不是一次失败的数值比较，不能据此复归告警或清空持续计时。
	if tv.Quality != QualityGood {
		return false, false
	}
	actualNum, aNum := asFloat64(tv.Value)
	threshNum, tNum := asFloat64(cond.Threshold)
	switch op {
	case "gt", "gte", "lt", "lte":
		// 质量和值都在，但类型对不上时同样不能当成“条件为假”，否则会清掉持续计时并复归告警。
		if !aNum || !tNum {
			return false, false
		}
		switch op {
		case "gt":
			return actualNum > threshNum, true
		case "gte":
			return actualNum >= threshNum, true
		case "lt":
			return actualNum < threshNum, true
		default:
			return actualNum <= threshNum, true
		}
	case "between", "outside":
		lo, hi, rOK := parseRangeThreshold(cond.Threshold)
		if !aNum || !rOK {
			return false, false
		}
		inRange := actualNum >= lo && actualNum <= hi
		if op == "between" {
			return inRange, true
		}
		return !inRange, true
	case "contains":
		needle := fmt.Sprint(cond.Threshold)
		return strings.Contains(fmt.Sprint(tv.Value), needle), true
	case "changed":
		if prev == nil || prev.Quality != QualityGood {
			return false, false
		}
		return !reflect.DeepEqual(prev.Value, tv.Value), true
	case "delta_gt":
		if prev == nil || prev.Quality != QualityGood || !aNum || !tNum {
			return false, false
		}
		prevNum, pOK := asFloat64(prev.Value)
		if !pOK {
			return false, false
		}
		return math.Abs(actualNum-prevNum) > threshNum, true
	case "eq":
		if aNum && tNum {
			return actualNum == threshNum, true
		}
		return fmt.Sprint(tv.Value) == fmt.Sprint(cond.Threshold), true
	case "neq":
		if aNum && tNum {
			return actualNum != threshNum, true
		}
		return fmt.Sprint(tv.Value) != fmt.Sprint(cond.Threshold), true
	default:
		return false, true
	}
}
