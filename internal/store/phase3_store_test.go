package store

import (
	"context"
	"testing"
	"time"

	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func TestStoreTemplatesAlarmsAndRules(t *testing.T) {
	s, err := New(config.StorageConfig{Driver: "sqlite", DSN: "file:phase3-store-test?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Templates
	tpl := &core.DeviceTemplate{
		ID:          "tpl-1",
		Name:        "Modbus Meter",
		Driver:      "modbus-tcp",
		GroupConfig: map[string]interface{}{"unitId": 1},
		Tags: []core.TemplateTag{
			{Name: "volt", Address: "40001", Type: core.TypeFloat32, Access: core.AccessRO},
		},
	}
	if err := s.SaveTemplate(ctx, tpl); err != nil {
		t.Fatalf("SaveTemplate failed: %v", err)
	}
	gotTpl, err := s.GetTemplate(ctx, "tpl-1")
	if err != nil || gotTpl == nil || len(gotTpl.Tags) != 1 || gotTpl.Tags[0].Address != "40001" {
		t.Fatalf("unexpected GetTemplate result: %+v err=%v", gotTpl, err)
	}
	listTpl, err := s.ListTemplates(ctx)
	if err != nil || len(listTpl) != 1 {
		t.Fatalf("unexpected ListTemplates result: %+v err=%v", listTpl, err)
	}

	// Alarms dedup + ack + resolve + reopen new episode
	a1, created, err := s.UpsertActiveAlarm(ctx, &core.AlarmRecord{
		DedupeKey:  "tag:g1:t1",
		SourceType: "tag",
		SourceID:   "g1:t1",
		Severity:   core.AlarmSeverityWarning,
		Message:    "read timeout",
	})
	if err != nil || !created || a1.Count != 1 {
		t.Fatalf("unexpected initial alarm: %+v created=%v err=%v", a1, created, err)
	}
	a2, created2, err := s.UpsertActiveAlarm(ctx, &core.AlarmRecord{
		DedupeKey:  "tag:g1:t1",
		SourceType: "tag",
		SourceID:   "g1:t1",
		Severity:   core.AlarmSeverityCritical,
		Message:    "still timeout",
	})
	if err != nil || created2 || a2.ID != a1.ID || a2.Count != 2 {
		t.Fatalf("expected deduplicated alarm count=2, got %+v created=%v err=%v", a2, created2, err)
	}
	acked, err := s.AckAlarm(ctx, a1.ID, "operator1")
	if err != nil || acked.Status != core.AlarmStatusAcknowledged || acked.AckedBy != "operator1" {
		t.Fatalf("unexpected AckAlarm: %+v err=%v", acked, err)
	}
	resolved, err := s.ResolveAlarmByKey(ctx, "tag:g1:t1")
	if err != nil || resolved == nil || resolved.Status != core.AlarmStatusResolved {
		t.Fatalf("unexpected ResolveAlarmByKey: %+v err=%v", resolved, err)
	}
	// New episode creates separate row
	a3, created3, err := s.UpsertActiveAlarm(ctx, &core.AlarmRecord{
		DedupeKey:  "tag:g1:t1",
		SourceType: "tag",
		SourceID:   "g1:t1",
		Severity:   core.AlarmSeverityWarning,
		Message:    "new episode",
	})
	if err != nil || !created3 || a3.ID == a1.ID {
		t.Fatalf("expected new episode after resolve, got %+v created=%v err=%v", a3, created3, err)
	}
	if _, err := s.ResolveAlarm(ctx, a3.ID); err != nil {
		t.Fatal(err)
	}
	pruned, err := s.PruneAlarms(ctx, time.Now().Add(time.Minute))
	if err != nil || pruned != 2 {
		t.Fatalf("expected 2 pruned resolved alarms, got %d (err=%v)", pruned, err)
	}

	// Rules (including explicit enabled=false)
	rule := &core.EdgeRule{
		ID:         "rule-1",
		Name:       "DisabledRule",
		Enabled:    false,
		Logic:      "and",
		Conditions: []core.RuleCondition{{TagName: "volt", Operator: "gt", Threshold: 250}},
		Actions:    []core.RuleAction{{Type: "log", Message: "overvoltage"}},
	}
	if err := s.SaveRule(ctx, rule); err != nil {
		t.Fatalf("SaveRule failed: %v", err)
	}
	gotRule, err := s.GetRule(ctx, "rule-1")
	if err != nil || gotRule == nil || gotRule.Enabled {
		t.Fatalf("expected rule persisted with Enabled=false, got %+v err=%v", gotRule, err)
	}
	if err := s.DeleteRule(ctx, "rule-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTemplate(ctx, "tpl-1"); err != nil {
		t.Fatal(err)
	}
}
