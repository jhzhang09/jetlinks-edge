package core

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type memAlarmStore struct {
	mu              sync.Mutex
	records         map[string]*AlarmRecord
	seq             int
	pruneCalls      int
	lastPruneBefore time.Time
}

func newMemAlarmStore() *memAlarmStore {
	return &memAlarmStore{records: map[string]*AlarmRecord{}}
}

func (m *memAlarmStore) ListAlarms(_ context.Context, filter AlarmFilter) ([]AlarmRecord, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []AlarmRecord
	for _, r := range m.records {
		if filter.Status != "" && r.Status != filter.Status {
			continue
		}
		if filter.Severity != "" && r.Severity != filter.Severity {
			continue
		}
		if filter.SourceType != "" && r.SourceType != filter.SourceType {
			continue
		}
		out = append(out, *r)
	}
	return out, int64(len(out)), nil
}

func (m *memAlarmStore) GetAlarm(_ context.Context, id string) (*AlarmRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.records[id]
	if !ok {
		return nil, nil
	}
	cp := *r
	return &cp, nil
}

func (m *memAlarmStore) UpsertActiveAlarm(_ context.Context, rec *AlarmRecord) (*AlarmRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for _, ex := range m.records {
		if ex.DedupeKey == rec.DedupeKey && (ex.Status == AlarmStatusActive || ex.Status == AlarmStatusAcknowledged) {
			ex.Count++
			ex.LastSeenAt = now
			ex.Message = rec.Message
			cp := *ex
			return &cp, false, nil
		}
	}
	m.seq++
	cp := *rec
	cp.ID = fmt.Sprintf("alm-%d", m.seq)
	cp.Status = AlarmStatusActive
	cp.Count = 1
	cp.FirstSeenAt = now
	cp.LastSeenAt = now
	m.records[cp.ID] = &cp
	ret := cp
	return &ret, true, nil
}

func (m *memAlarmStore) ResolveAlarmByKey(_ context.Context, dedupeKey string) (*AlarmRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for _, ex := range m.records {
		if ex.DedupeKey == dedupeKey && (ex.Status == AlarmStatusActive || ex.Status == AlarmStatusAcknowledged) {
			ex.Status = AlarmStatusResolved
			ex.ResolvedAt = &now
			cp := *ex
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *memAlarmStore) AckAlarm(_ context.Context, id, user string) (*AlarmRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ex, ok := m.records[id]
	if !ok {
		return nil, nil
	}
	now := time.Now()
	ex.Status = AlarmStatusAcknowledged
	ex.AckedAt = &now
	ex.AckedBy = user
	cp := *ex
	return &cp, nil
}

func (m *memAlarmStore) ResolveAlarm(_ context.Context, id string) (*AlarmRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ex, ok := m.records[id]
	if !ok {
		return nil, nil
	}
	now := time.Now()
	ex.Status = AlarmStatusResolved
	ex.ResolvedAt = &now
	cp := *ex
	return &cp, nil
}

func (m *memAlarmStore) PruneAlarms(_ context.Context, before time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneCalls++
	m.lastPruneBefore = before
	var count int64
	for id, r := range m.records {
		if r.Status == AlarmStatusResolved && r.LastSeenAt.Before(before) {
			delete(m.records, id)
			count++
		}
	}
	return count, nil
}

func (m *memAlarmStore) ListOpenDedupeKeys(context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0)
	seen := map[string]struct{}{}
	for _, r := range m.records {
		if r.DedupeKey == "" || (r.Status != AlarmStatusActive && r.Status != AlarmStatusAcknowledged) {
			continue
		}
		if _, ok := seen[r.DedupeKey]; ok {
			continue
		}
		seen[r.DedupeKey] = struct{}{}
		out = append(out, r.DedupeKey)
	}
	return out, nil
}

type memRuleStore struct {
	mu    sync.Mutex
	rules map[string]EdgeRule
}

func (m *memRuleStore) ListRules(context.Context) ([]EdgeRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]EdgeRule, 0, len(m.rules))
	for _, r := range m.rules {
		out = append(out, r)
	}
	return out, nil
}
func (m *memRuleStore) GetRule(_ context.Context, id string) (*EdgeRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rules[id]
	if !ok {
		return nil, nil
	}
	return &r, nil
}
func (m *memRuleStore) SaveRule(_ context.Context, r *EdgeRule) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rules[r.ID] = *r
	return nil
}
func (m *memRuleStore) DeleteRule(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rules, id)
	return nil
}

func waitUntilCond(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}

func TestAlarmManagerDeduplicatesAndAutoResolves(t *testing.T) {
	st := newMemAlarmStore()
	bus := NewEventBus()
	mgr := NewAlarmManager(st, bus)
	if err := mgr.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()

	raisedCh, unsub1 := bus.Subscribe("alarm/raised", 8)
	resolvedCh, unsub2 := bus.Subscribe("alarm/resolved", 8)
	defer unsub1()
	defer unsub2()

	bus.Publish("group/data/g1", Event{
		Topic: "group/data/g1",
		Payload: SampleBatch{
			GroupID:   "g1",
			GroupName: "PLC-1",
			Values: []TagValue{
				{TagID: "t1", Name: "temp", Quality: QualityBad, Error: "timeout"},
			},
			Timestamp: time.Now(),
		},
	})
	bus.Publish("group/data/g1", Event{
		Topic: "group/data/g1",
		Payload: SampleBatch{
			GroupID:   "g1",
			GroupName: "PLC-1",
			Values: []TagValue{
				{TagID: "t1", Name: "temp", Quality: QualityBad, Error: "timeout"},
			},
			Timestamp: time.Now(),
		},
	})

	select {
	case <-raisedCh:
	case <-time.After(time.Second):
		t.Fatal("expected alarm/raised event")
	}

	waitUntilCond(t, time.Second, func() bool {
		items, _, _ := mgr.List(context.Background(), AlarmFilter{Status: AlarmStatusActive})
		return len(items) == 1 && items[0].Count == 2
	}, "expected 1 deduplicated active alarm with count=2")

	// Recover quality -> auto resolve
	bus.Publish("group/data/g1", Event{
		Topic: "group/data/g1",
		Payload: SampleBatch{
			GroupID:   "g1",
			GroupName: "PLC-1",
			Values: []TagValue{
				{TagID: "t1", Name: "temp", Quality: QualityGood, Value: 25.0},
			},
			Timestamp: time.Now(),
		},
	})
	select {
	case <-resolvedCh:
	case <-time.After(time.Second):
		t.Fatal("expected alarm/resolved event on recovery")
	}
	waitUntilCond(t, time.Second, func() bool {
		return mgr.ActiveCount(context.Background()) == 0
	}, "expected 0 active alarms after recovery")
}

func TestRuleEngineDurationCooldownAndActions(t *testing.T) {
	bus := NewEventBus()
	alarmStore := newMemAlarmStore()
	alarms := NewAlarmManager(alarmStore, bus)
	if err := alarms.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer alarms.Stop()

	ruleStore := &memRuleStore{rules: map[string]EdgeRule{
		"r1": {
			ID:         "r1",
			Name:       "HighTemp",
			Enabled:    true,
			GroupID:    "g1",
			Logic:      "and",
			DurationMs: 40,
			CooldownMs: 200,
			Conditions: []RuleCondition{{TagName: "temp", Operator: "gt", Threshold: float64(80)}},
			Actions: []RuleAction{
				{Type: "raise_alarm", Severity: AlarmSeverityCritical, Message: "overheat"},
				{Type: "log", Message: "logged overheat"},
			},
		},
	}}

	engine := NewRuleEngine(ruleStore, nil, alarms, bus)
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer engine.Stop()

	t0 := time.Now()
	// Sample 1 at t0 -> starts duration window, must NOT fire yet
	bus.Publish("group/data/g1", Event{
		Topic: "group/data/g1",
		Payload: SampleBatch{
			GroupID:   "g1",
			GroupName: "G1",
			Timestamp: t0,
			Values:    []TagValue{{TagID: "t1", Name: "temp", Quality: QualityGood, Value: 85.0}},
		},
	})
	time.Sleep(25 * time.Millisecond)
	if alarms.ActiveCount(context.Background()) != 0 {
		t.Fatal("rule must wait for DurationMs before firing")
	}

	// Sample 2 at t0+60ms -> satisfies DurationMs, MUST fire once
	bus.Publish("group/data/g1", Event{
		Topic: "group/data/g1",
		Payload: SampleBatch{
			GroupID:   "g1",
			GroupName: "G1",
			Timestamp: t0.Add(60 * time.Millisecond),
			Values:    []TagValue{{TagID: "t1", Name: "temp", Quality: QualityGood, Value: 90.0}},
		},
	})
	waitUntilCond(t, time.Second, func() bool {
		return alarms.ActiveCount(context.Background()) == 1
	}, "expected 1 active rule alarm after DurationMs")

	// Sample 3 at t0+100ms -> inside CooldownMs, should NOT increment alarm count
	bus.Publish("group/data/g1", Event{
		Topic: "group/data/g1",
		Payload: SampleBatch{
			GroupID:   "g1",
			GroupName: "G1",
			Timestamp: t0.Add(100 * time.Millisecond),
			Values:    []TagValue{{TagID: "t1", Name: "temp", Quality: QualityGood, Value: 92.0}},
		},
	})
	time.Sleep(25 * time.Millisecond)
	active, _, _ := alarms.List(context.Background(), AlarmFilter{Status: AlarmStatusActive})
	if len(active) != 1 || active[0].Count != 1 {
		t.Fatalf("expected cooldown to suppress duplicate trigger, got %+v", active)
	}

	// Condition clears -> auto-resolves rule alarm
	bus.Publish("group/data/g1", Event{
		Topic: "group/data/g1",
		Payload: SampleBatch{
			GroupID:   "g1",
			GroupName: "G1",
			Timestamp: t0.Add(300 * time.Millisecond),
			Values:    []TagValue{{TagID: "t1", Name: "temp", Quality: QualityGood, Value: 60.0}},
		},
	})
	waitUntilCond(t, time.Second, func() bool {
		return alarms.ActiveCount(context.Background()) == 0
	}, "expected rule alarm resolved when condition clears")
}

func TestEvaluateRuleConditionsNumericWidthsAndBadQuality(t *testing.T) {
	rule := EdgeRule{
		Logic: "and",
		Conditions: []RuleCondition{
			{TagName: "reg", Operator: "gt", Threshold: float64(10)},
			{TagName: "word", Operator: "lte", Threshold: float64(20)},
		},
	}
	matched, unknown, _ := EvaluateRuleConditions(rule, map[string]TagValue{
		"reg":  {Name: "reg", Quality: QualityGood, Value: int16(11)},
		"word": {Name: "word", Quality: QualityGood, Value: uint16(20)},
	})
	if !matched || unknown {
		t.Fatalf("int16/uint16 comparison matched=%v unknown=%v", matched, unknown)
	}
	matched, unknown, _ = EvaluateRuleConditions(rule, map[string]TagValue{
		"reg":  {Name: "reg", Quality: QualityBad, Value: int16(11)},
		"word": {Name: "word", Quality: QualityGood, Value: uint16(20)},
	})
	if matched || !unknown {
		t.Fatalf("bad quality should be unknown, matched=%v unknown=%v", matched, unknown)
	}
	badRule := EdgeRule{Logic: "or", Conditions: []RuleCondition{{TagName: "reg", Operator: "bad_quality"}}}
	matched, unknown, _ = EvaluateRuleConditions(badRule, map[string]TagValue{
		"reg": {Name: "reg", Quality: QualityBad, Value: int16(11)},
	})
	if !matched || unknown {
		t.Fatalf("bad_quality operator matched=%v unknown=%v", matched, unknown)
	}
	matched, unknown, _ = EvaluateRuleConditions(rule, map[string]TagValue{
		"reg":  {Name: "reg", Quality: QualityGood, Value: "hot"},
		"word": {Name: "word", Quality: QualityGood, Value: uint16(20)},
	})
	if matched || !unknown {
		t.Fatalf("non-numeric comparison should be unknown, matched=%v unknown=%v", matched, unknown)
	}
	matched, unknown, _ = EvaluateRuleConditions(rule, map[string]TagValue{
		"reg":  {Name: "reg", Quality: QualityGood, Value: "hot"},
		"word": {Name: "word", Quality: QualityGood, Value: uint16(21)},
	})
	if matched || unknown {
		t.Fatalf("known false must win over a sibling unknown, matched=%v unknown=%v", matched, unknown)
	}
}

func TestRuleBadQualityKeepsDurationAndActiveAlarm(t *testing.T) {
	st := newMemAlarmStore()
	bus := NewEventBus()
	alarms := NewAlarmManager(st, nil)
	if err := alarms.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer alarms.Stop()
	ruleStore := &memRuleStore{rules: map[string]EdgeRule{
		"r1": {
			ID: "r1", Name: "High", Enabled: true, GroupID: "g1", Logic: "and", DurationMs: 40,
			Conditions: []RuleCondition{{TagName: "temp", Operator: "gt", Threshold: float64(80)}},
			Actions:    []RuleAction{{Type: "raise_alarm", Message: "hot"}},
		},
	}}
	engine := NewRuleEngine(ruleStore, nil, alarms, bus)
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer engine.Stop()

	t0 := time.Now()
	publishRuleSample(bus, t0, QualityGood, 90.0)
	publishRuleSample(bus, t0.Add(10*time.Millisecond), QualityBad, 90.0)
	publishRuleSample(bus, t0.Add(50*time.Millisecond), QualityGood, 90.0)
	waitUntilCond(t, time.Second, func() bool {
		return alarms.ActiveCount(context.Background()) == 1
	}, "bad sample must not restart the duration window")

	publishRuleSample(bus, t0.Add(80*time.Millisecond), QualityBad, 1.0)
	time.Sleep(30 * time.Millisecond)
	if alarms.ActiveCount(context.Background()) != 1 {
		t.Fatal("bad quality resolved an active rule alarm")
	}
	publishRuleSample(bus, t0.Add(120*time.Millisecond), QualityGood, 10.0)
	waitUntilCond(t, time.Second, func() bool {
		return alarms.ActiveCount(context.Background()) == 0
	}, "good-quality miss should resolve the alarm")
}

func TestRuleAlarmRestoredOnStartAndResolvedWhenDisabled(t *testing.T) {
	st := newMemAlarmStore()
	st.records["a"] = &AlarmRecord{
		ID: "a", DedupeKey: "rule:r1:g1", Status: AlarmStatusActive, Message: "hot",
	}
	alarms := NewAlarmManager(st, nil)
	if err := alarms.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer alarms.Stop()
	rule := EdgeRule{
		ID: "r1", Name: "High", Enabled: true, GroupID: "g1", Logic: "and",
		Conditions: []RuleCondition{{TagName: "temp", Operator: "gt", Threshold: float64(80)}},
		Actions:    []RuleAction{{Type: "raise_alarm", Message: "hot"}},
	}
	ruleStore := &memRuleStore{rules: map[string]EdgeRule{"r1": rule}}
	bus := NewEventBus()
	engine := NewRuleEngine(ruleStore, nil, alarms, bus)
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer engine.Stop()

	publishRuleSample(bus, time.Now(), QualityGood, 10.0)
	waitUntilCond(t, time.Second, func() bool {
		return alarms.ActiveCount(context.Background()) == 0
	}, "restarted rule engine should resolve a restored alarm when the condition is clear")

	if _, err := alarms.Raise(context.Background(), AlarmRecord{
		DedupeKey: "rule:r1:g1", Status: AlarmStatusActive, Message: "hot", SourceType: "rule",
	}); err != nil {
		t.Fatal(err)
	}
	rule.Enabled = false
	ruleStore.rules["r1"] = rule
	if err := engine.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if alarms.ActiveCount(context.Background()) != 0 {
		t.Fatal("disabling a rule should resolve its open alarm")
	}
}

func publishRuleSample(bus *EventBus, at time.Time, quality Quality, value interface{}) {
	bus.Publish("group/data/g1", Event{
		Topic: "group/data/g1",
		Payload: SampleBatch{
			GroupID: "g1", GroupName: "G1", Timestamp: at,
			Values: []TagValue{{TagID: "t1", Name: "temp", Quality: quality, Value: value}},
		},
	})
}

type captureEventNorth struct {
	mu   sync.Mutex
	msgs []NorthMessage
}

func (c *captureEventNorth) OnMessage(_ context.Context, msg NorthMessage) error {
	c.mu.Lock()
	c.msgs = append(c.msgs, msg)
	c.mu.Unlock()
	return nil
}

func TestRuleEngineNewOperatorsTemplateEmitEventAndSnapshots(t *testing.T) {
	// 1. Evaluate new operators: between, outside, contains, changed, delta_gt
	cur := map[string]TagValue{
		"temp":   {Name: "temp", Value: 25.0, Quality: QualityGood},
		"status": {Name: "status", Value: "ALARM_OVERHEAT", Quality: QualityGood},
	}
	prev := map[string]TagValue{
		"temp":   {Name: "temp", Value: 20.0, Quality: QualityGood},
		"status": {Name: "status", Value: "NORMAL", Quality: QualityGood},
	}

	m, u, _ := EvaluateRuleConditionsWithPrev(EdgeRule{
		Logic:      "and",
		Conditions: []RuleCondition{{TagName: "temp", Operator: "between", Threshold: "20,30"}},
	}, cur, prev)
	if !m || u {
		t.Fatalf("between want (true,false), got (%v,%v)", m, u)
	}
	m, u, _ = EvaluateRuleConditionsWithPrev(EdgeRule{
		Logic:      "and",
		Conditions: []RuleCondition{{TagName: "temp", Operator: "outside", Threshold: []interface{}{20.0, 24.0}}},
	}, cur, prev)
	if !m || u {
		t.Fatalf("outside want (true,false), got (%v,%v)", m, u)
	}
	m, u, _ = EvaluateRuleConditionsWithPrev(EdgeRule{
		Logic:      "and",
		Conditions: []RuleCondition{{TagName: "status", Operator: "contains", Threshold: "OVERHEAT"}},
	}, cur, prev)
	if !m || u {
		t.Fatalf("contains want (true,false), got (%v,%v)", m, u)
	}
	// changed/delta_gt without prev must return unknown=true
	m, u, _ = EvaluateRuleConditionsWithPrev(EdgeRule{
		Logic:      "and",
		Conditions: []RuleCondition{{TagName: "temp", Operator: "changed"}},
	}, cur, nil)
	if m || !u {
		t.Fatalf("changed without prev want (false,true), got (%v,%v)", m, u)
	}
	m, u, _ = EvaluateRuleConditionsWithPrev(EdgeRule{
		Logic:      "and",
		Conditions: []RuleCondition{{TagName: "temp", Operator: "delta_gt", Threshold: 3.0}},
	}, cur, prev)
	if !m || u {
		t.Fatalf("delta_gt want (true,false), got (%v,%v)", m, u)
	}

	// 2. Message template rendering
	batch := SampleBatch{
		GroupID: "g1", GroupName: "Line-1", Timestamp: time.Unix(1700000000, 0).UTC(),
	}
	rendered := renderRuleMessage("{{rule}}@{{group}}({{groupId}}): temp={{tag.temp}}", EdgeRule{ID: "r1", Name: "Hot"}, batch, cur)
	want := "Hot@Line-1(g1): temp=25"
	if rendered != want {
		t.Fatalf("renderRuleMessage = %q, want %q", rendered, want)
	}

	// 3. End-to-end emit_event + RuntimeSnapshots + TriggeredTotal
	northCap := &captureEventNorth{}
	runner := &Runner{
		groups: map[string]*groupRuntime{
			"g1": {group: &Group{ID: "g1", Name: "Line-1", NorthAppID: "n1", Device: DeviceConfig{ProductID: "p1", DeviceID: "d1"}}},
		},
		northApps: map[string]*northAppRuntime{
			"n1": {handler: northCap},
		},
	}
	ruleStore := &memRuleStore{rules: map[string]EdgeRule{
		"r-ev": {
			ID:      "r-ev",
			Name:    "TempJump",
			Enabled: true,
			GroupID: "g1",
			Logic:   "and",
			Conditions: []RuleCondition{
				{TagName: "temp", Operator: "delta_gt", Threshold: 4.0},
			},
			Actions: []RuleAction{
				{Type: "emit_event", EventID: "temp-jump", Message: "jump to {{tag.temp}} on {{group}}"},
			},
		},
	}}
	bus := NewEventBus()
	engine := NewRuleEngine(ruleStore, runner, nil, bus)
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer engine.Stop()

	// First sample primes prevValues (no false trigger).
	publishRuleSample(bus, time.Now(), QualityGood, 20.0)
	time.Sleep(30 * time.Millisecond)
	if engine.TriggeredTotal() != 0 {
		t.Fatalf("expected 0 triggers on first sample, got %d", engine.TriggeredTotal())
	}
	// Second sample jumps by +10 > 4 -> triggers emit_event.
	publishRuleSample(bus, time.Now().Add(time.Second), QualityGood, 30.0)
	waitUntilCond(t, time.Second, func() bool {
		northCap.mu.Lock()
		defer northCap.mu.Unlock()
		return len(northCap.msgs) == 1
	}, "expected emit_event message to be forwarded to northbound app")

	northCap.mu.Lock()
	evMsg := northCap.msgs[0]
	northCap.mu.Unlock()
	if evMsg.Type != "event" || evMsg.Payload["event"] != "temp-jump" {
		t.Fatalf("unexpected event message: %+v", evMsg)
	}
	dataMap, _ := evMsg.Payload["data"].(map[string]interface{})
	if dataMap["message"] != "jump to 30 on G1" {
		t.Fatalf("unexpected event message template output: %+v", dataMap)
	}
	snaps := engine.RuntimeSnapshots()
	if len(snaps) != 1 || snaps[0].TriggerCount != 1 || engine.TriggeredTotal() != 1 {
		t.Fatalf("unexpected runtime snapshots: %+v total=%d", snaps, engine.TriggeredTotal())
	}
}

func TestAlarmManagerScheduledPruning(t *testing.T) {
	st := newMemAlarmStore()
	oldTime := time.Now().Add(-48 * time.Hour)
	st.records["old-resolved"] = &AlarmRecord{ID: "old-resolved", Status: AlarmStatusResolved, LastSeenAt: oldTime}
	st.records["new-resolved"] = &AlarmRecord{ID: "new-resolved", Status: AlarmStatusResolved, LastSeenAt: time.Now()}
	st.records["old-active"] = &AlarmRecord{ID: "old-active", Status: AlarmStatusActive, LastSeenAt: oldTime}

	mgr := NewAlarmManager(st, NewEventBus())
	mgr.SetRetention(24 * time.Hour)
	mgr.SetPruneInterval(25 * time.Millisecond)

	if err := mgr.Start(context.Background()); err != nil {
		t.Fatalf("AlarmManager.Start failed: %v", err)
	}
	waitUntilCond(t, time.Second, func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.pruneCalls >= 2
	}, "expected startup + periodic PruneAlarms calls")
	mgr.Stop()

	st.mu.Lock()
	defer st.mu.Unlock()
	if _, exists := st.records["old-resolved"]; exists {
		t.Fatal("expected old resolved alarm to be pruned")
	}
	if _, exists := st.records["new-resolved"]; !exists {
		t.Fatal("expected recent resolved alarm to be preserved")
	}
	if _, exists := st.records["old-active"]; !exists {
		t.Fatal("expected active alarm to never be pruned")
	}
}
