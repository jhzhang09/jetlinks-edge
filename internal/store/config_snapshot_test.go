package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func TestApplyConfigSnapshotRollsBackAndKeepsDisabled(t *testing.T) {
	s, err := New(config.StorageConfig{
		Driver: "sqlite",
		DSN:    filepath.Join(t.TempDir(), "edge.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.SaveConnection(ctx, &core.Connection{ID: "old", Name: "old", Driver: "modbus-tcp", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	err = s.ApplyConfigSnapshot(ctx, ConfigSnapshot{
		Connections: []core.Connection{{ID: "new", Name: "new", Driver: "modbus-tcp", Enabled: false}},
		Tags: []core.Tag{
			{ID: "t1", GroupID: "g1", Name: "same"},
			{ID: "t2", GroupID: "g1", Name: "same"},
		},
	}, true)
	if err == nil {
		t.Fatal("expected duplicate tag name to abort the snapshot")
	}
	old, err := s.GetConnection(ctx, "old")
	if err != nil {
		t.Fatal(err)
	}
	if old == nil {
		t.Fatal("failed replace removed the previous connection")
	}
	if got, _ := s.GetConnection(ctx, "new"); got != nil {
		t.Fatal("failed replace committed the new connection")
	}

	if err := s.ApplyConfigSnapshot(ctx, ConfigSnapshot{
		Connections: []core.Connection{{ID: "kept", Name: "kept", Driver: "modbus-tcp", Enabled: false}},
		Groups: []core.Group{{
			ID: "g1", Name: "g1", ConnectionID: "kept", Enabled: false, Mode: core.GroupModePoll, IntervalMs: 1000,
		}},
	}, true); err != nil {
		t.Fatal(err)
	}
	kept, err := s.GetConnection(ctx, "kept")
	if err != nil || kept == nil || kept.Enabled {
		t.Fatalf("disabled connection was not kept, got %+v err=%v", kept, err)
	}
	group, err := s.GetGroup(ctx, "g1")
	if err != nil || group == nil || group.Enabled {
		t.Fatalf("disabled group was not kept, got %+v err=%v", group, err)
	}
	if old, _ = s.GetConnection(ctx, "old"); old != nil {
		t.Fatal("successful replace left the previous connection")
	}
}

func TestApplyConfigSnapshotRejectsEmptyBinding(t *testing.T) {
	s, err := New(config.StorageConfig{
		Driver: "sqlite",
		DSN:    filepath.Join(t.TempDir(), "edge.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.SaveConnection(ctx, &core.Connection{ID: "old", Name: "old", Driver: "modbus-tcp", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	err = s.ApplyConfigSnapshot(ctx, ConfigSnapshot{
		Connections: []core.Connection{{ID: "new", Name: "new", Driver: "modbus-tcp", Enabled: true}},
		Bindings:    []core.GroupNorthAppBinding{{GroupID: "g1"}},
	}, true)
	if err == nil || !strings.Contains(err.Error(), "groupId and northAppId are required") {
		t.Fatalf("expected empty binding to abort the snapshot, got %v", err)
	}
	old, err := s.GetConnection(ctx, "old")
	if err != nil || old == nil {
		t.Fatalf("empty binding replace committed, old=%v err=%v", old, err)
	}
	if got, _ := s.GetConnection(ctx, "new"); got != nil {
		t.Fatal("empty binding replace committed the new connection")
	}
}
