package core

import (
	"context"
	"testing"
	"time"
)

// Author: jhzhang
// Date: 2026-12-19

type memRuntimeStore struct {
	memRuleStore
	runs map[string]RuleRuntimeRecord
}

func (m *memRuntimeStore) ListRuleRuntimes(context.Context) ([]RuleRuntimeRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]RuleRuntimeRecord, 0, len(m.runs))
	for _, row := range m.runs {
		out = append(out, row)
	}
	return out, nil
}

func (m *memRuntimeStore) SaveRuleRuntime(_ context.Context, rec *RuleRuntimeRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runs == nil {
		m.runs = map[string]RuleRuntimeRecord{}
	}
	m.runs[rec.Key] = *rec
	return nil
}

func (m *memRuntimeStore) DeleteRuleRuntime(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.runs, key)
	return nil
}

func TestRuleDurationSurvivesRestart(t *testing.T) {
	store := &memRuntimeStore{memRuleStore: memRuleStore{rules: map[string]EdgeRule{
		"r1": {
			ID: "r1", Name: "hold", Enabled: true, GroupID: "g1", Logic: "and", DurationMs: 1000,
			Conditions: []RuleCondition{{TagName: "temp", Operator: "gt", Threshold: float64(10)}},
			Actions:    []RuleAction{{Type: "log", Message: "hit"}},
		},
	}}}
	start := time.Now().Add(-800 * time.Millisecond).UTC().Truncate(time.Millisecond)
	engine := NewRuleEngine(store, nil, nil, nil)
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	engine.evaluateBatch(context.Background(), SampleBatch{
		GroupID: "g1", Timestamp: start,
		Values: []TagValue{{Name: "temp", Quality: QualityGood, Value: 20.0}},
	})
	engine.Stop()
	if len(store.runs) != 1 {
		t.Fatalf("saved runtimes = %d", len(store.runs))
	}

	next := NewRuleEngine(store, nil, nil, nil)
	if err := next.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer next.Stop()
	later := start.Add(900 * time.Millisecond)
	next.evaluateBatch(context.Background(), SampleBatch{
		GroupID: "g1", Timestamp: later,
		Values: []TagValue{{Name: "temp", Quality: QualityGood, Value: 20.0}},
	})
	next.mu.Lock()
	state := next.states[ruleRuntimeKey{ruleID: "r1", groupID: "g1"}]
	if state == nil || !state.pendingSince.Equal(start) {
		next.mu.Unlock()
		t.Fatalf("pending reset: %+v", state)
	}
	if !state.lastFired.IsZero() {
		next.mu.Unlock()
		t.Fatal("rule fired before the saved duration elapsed")
	}
	next.mu.Unlock()

	done := start.Add(1000 * time.Millisecond)
	next.evaluateBatch(context.Background(), SampleBatch{
		GroupID: "g1", Timestamp: done,
		Values: []TagValue{{Name: "temp", Quality: QualityGood, Value: 20.0}},
	})
	next.mu.Lock()
	defer next.mu.Unlock()
	state = next.states[ruleRuntimeKey{ruleID: "r1", groupID: "g1"}]
	if state == nil || !state.lastFired.Equal(done) {
		t.Fatalf("lastFired = %+v, want %s", state, done)
	}
}
