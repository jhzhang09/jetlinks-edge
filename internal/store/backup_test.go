package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func openTestFileStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	dsn := filepath.Join(dir, "edge.db")
	st, err := New(config.StorageConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, dsn
}

func TestBackupRestoreUploadAndOfflineRestore(t *testing.T) {
	ctx := context.Background()
	st, dsn := openTestFileStore(t)

	if err := st.SaveConnection(ctx, &core.Connection{
		ID:      "c-orig",
		Name:    "Orig PLC",
		Driver:  "modbus-tcp",
		Enabled: true,
		Config:  map[string]interface{}{"host": "127.0.0.1"},
	}); err != nil {
		t.Fatal(err)
	}

	snap, err := st.CreateBackup(ctx, 10)
	if err != nil {
		t.Fatalf("CreateBackup failed: %v", err)
	}
	status := st.BackupStatus()
	if !status.Supported || status.CreatedTotal != 1 || status.LastBackupAt == nil {
		t.Fatalf("unexpected backup status: %+v", status)
	}

	// Mutate database after snapshot.
	if err := st.SaveConnection(ctx, &core.Connection{
		ID:      "c-after",
		Name:    "After Snap",
		Driver:  "modbus-tcp",
		Enabled: true,
		Config:  map[string]interface{}{"host": "10.0.0.1"},
	}); err != nil {
		t.Fatal(err)
	}

	// Online atomic restore reverts DB and creates pre-restore safety snapshot.
	res, err := st.RestoreFromBackup(ctx, snap.Name)
	if err != nil {
		t.Fatalf("RestoreFromBackup failed: %v", err)
	}
	if res.RestoredFrom != snap.Name || !strings.HasPrefix(res.PreRestoreBackup, "pre-restore-") || res.TablesRestored == 0 {
		t.Fatalf("unexpected restore result: %+v", res)
	}
	conns, err := st.ListConnections(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(conns) != 1 || conns[0].ID != "c-orig" {
		t.Fatalf("expected only c-orig after restore, got %+v", conns)
	}

	// Upload valid snapshot.
	snapPath, err := st.ResolveBackupPath(snap.Name)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	uploaded, err := st.SaveUploadedBackup(bytes.NewReader(raw), "field-node.db", 10<<20)
	if err != nil {
		t.Fatalf("SaveUploadedBackup valid failed: %v", err)
	}
	if !strings.HasPrefix(uploaded.Name, "uploaded-") || !strings.HasSuffix(uploaded.Name, "-field-node.db") {
		t.Fatalf("unexpected uploaded name: %s", uploaded.Name)
	}

	// Reject non-SQLite payload.
	if _, err := st.SaveUploadedBackup(strings.NewReader("not a database"), "bad.db", 10<<20); !errors.Is(err, ErrInvalidBackupFile) {
		t.Fatalf("expected ErrInvalidBackupFile for garbage, got %v", err)
	}

	// Reject valid SQLite DB missing gateway schema tables.
	foreignPath := filepath.Join(t.TempDir(), "foreign.db")
	foreignDB, err := gorm.Open(sqlite.Open(foreignPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := foreignDB.Exec("CREATE TABLE random_tbl (id INT);").Error; err != nil {
		t.Fatal(err)
	}
	fSQL, _ := foreignDB.DB()
	_ = fSQL.Close()
	foreignBytes, _ := os.ReadFile(foreignPath)
	if _, err := st.SaveUploadedBackup(bytes.NewReader(foreignBytes), "foreign.db", 10<<20); !errors.Is(err, ErrInvalidBackupFile) {
		t.Fatalf("expected ErrInvalidBackupFile for foreign schema, got %v", err)
	}

	// Offline CLI restore helper.
	offlineTarget := filepath.Join(t.TempDir(), "target.db")
	if err := copyFileSync(dsn, offlineTarget, 0o640); err != nil {
		t.Fatal(err)
	}
	preCopy, err := RestoreSQLiteFile(offlineTarget, snapPath)
	if err != nil {
		t.Fatalf("RestoreSQLiteFile failed: %v", err)
	}
	if preCopy == "" {
		t.Fatal("expected pre-restore backup path for existing target")
	}
	if _, err := os.Stat(preCopy); err != nil {
		t.Fatalf("pre-restore copy missing: %v", err)
	}
}

func TestStartBackupScheduler(t *testing.T) {
	st, _ := openTestFileStore(t)
	st.SetBackupPolicy(50*time.Millisecond, 3)
	stop := st.StartBackupScheduler(context.Background())
	defer stop()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if st.BackupStatus().CreatedTotal >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st.BackupStatus().CreatedTotal == 0 {
		t.Fatal("expected scheduler to create at least 1 backup")
	}
}
