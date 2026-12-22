package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jhzhang09/jetlinks-edge/internal/config"
	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func TestAtRestEncryptionRoundTripAndCompatibility(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "encrypted.db")
	const key = "super-secret-master-key-1234"
	ctx := context.Background()

	// 1. Open with encryption enabled and store sensitive entities.
	st, err := New(config.StorageConfig{Driver: "sqlite", DSN: dbPath, EncryptionKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatal(err)
	}

	conn := &core.Connection{
		ID:     "conn-1",
		Name:   "PLC",
		Driver: "opcua",
		Config: map[string]interface{}{"endpoint": "opc.tcp://127.0.0.1:4840", "password": "top-secret-opcua-password"},
	}
	if err := st.CreateConnection(ctx, conn); err != nil {
		t.Fatal(err)
	}
	app := &core.NorthApp{
		ID:     "north-1",
		Name:   "MQTT",
		Type:   "mqtt",
		Config: map[string]interface{}{"broker": "tcp://127.0.0.1:1883", "password": "top-secret-mqtt-password"},
	}
	if err := st.CreateNorthApp(ctx, app); err != nil {
		t.Fatal(err)
	}
	grp := &core.Group{
		ID:           "grp-1",
		Name:         "Pump",
		ConnectionID: "conn-1",
		IntervalMs:   1000,
		Config:       map[string]interface{}{"token": "group-secret-token"},
		Device: core.DeviceConfig{
			ProductID: "p1",
			DeviceID:  "d1",
			SecureID:  "sid-1",
			SecureKey: "device-secret-key",
		},
	}
	if err := st.CreateGroup(ctx, grp); err != nil {
		t.Fatal(err)
	}
	// Caller structs remain uncorrupted in memory.
	if grp.Device.SecureKey != "device-secret-key" {
		t.Fatalf("caller Device.SecureKey was mutated: %q", grp.Device.SecureKey)
	}

	// Verify raw SQLite rows are encrypted and do not contain plaintext secrets.
	var rawConnCfg, rawAppCfg, rawGrpCfg, rawSecureKey string
	if err := st.DB().Raw("SELECT config FROM connections WHERE id = 'conn-1'").Scan(&rawConnCfg).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Raw("SELECT config FROM north_apps WHERE id = 'north-1'").Scan(&rawAppCfg).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Raw("SELECT config FROM groups WHERE id = 'grp-1'").Scan(&rawGrpCfg).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Raw("SELECT device_secure_key FROM groups WHERE id = 'grp-1'").Scan(&rawSecureKey).Error; err != nil {
		t.Fatal(err)
	}
	for label, raw := range map[string]string{
		"connection.config": rawConnCfg,
		"north_app.config":  rawAppCfg,
		"group.config":      rawGrpCfg,
		"device.secure_key": rawSecureKey,
	} {
		if !strings.HasPrefix(raw, encryptedPrefix) {
			t.Fatalf("expected %s to be encrypted, got %q", label, raw)
		}
	}
	if strings.Contains(rawConnCfg, "top-secret-opcua-password") || strings.Contains(rawAppCfg, "top-secret-mqtt-password") || strings.Contains(rawGrpCfg, "group-secret-token") || strings.Contains(rawSecureKey, "device-secret-key") {
		t.Fatal("plaintext secret leaked into raw SQLite row")
	}

	// ApplyConfigSnapshot also encrypts rows.
	snapConn := core.Connection{ID: "conn-snap", Name: "Snap", Driver: "modbus", Config: map[string]interface{}{"secret": "snap-secret-val"}}
	snapApp := core.NorthApp{ID: "north-snap", Name: "SnapApp", Type: "mqtt", Config: map[string]interface{}{"token": "snap-north-token"}}
	snapGrp := core.Group{ID: "grp-snap", Name: "SnapGrp", ConnectionID: "conn-snap", IntervalMs: 1000, Config: map[string]interface{}{"k": "snap-grp-val"}, Device: core.DeviceConfig{SecureKey: "snap-device-key"}}
	if err := st.ApplyConfigSnapshot(ctx, ConfigSnapshot{
		Connections: []core.Connection{snapConn},
		NorthApps:   []core.NorthApp{snapApp},
		Groups:      []core.Group{snapGrp},
	}, false); err != nil {
		t.Fatal(err)
	}
	var rawSnapConn string
	_ = st.DB().Raw("SELECT config FROM connections WHERE id = 'conn-snap'").Scan(&rawSnapConn).Error
	if !strings.HasPrefix(rawSnapConn, encryptedPrefix) {
		t.Fatalf("expected snapshot connection config to be encrypted, got %q", rawSnapConn)
	}
	_ = st.Close()

	// 2. Re-open with same key and verify transparent decryption.
	st2, err := New(config.StorageConfig{Driver: "sqlite", DSN: dbPath, EncryptionKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st2.Close() }()
	gotConn, err := st2.GetConnection(ctx, "conn-1")
	if err != nil || gotConn.Config["password"] != "top-secret-opcua-password" {
		t.Fatalf("failed to decrypt connection: %+v err=%v", gotConn, err)
	}
	gotApp, err := st2.GetNorthApp(ctx, "north-1")
	if err != nil || gotApp.Config["password"] != "top-secret-mqtt-password" {
		t.Fatalf("failed to decrypt north app: %+v err=%v", gotApp, err)
	}
	gotGrp, err := st2.GetGroup(ctx, "grp-1")
	if err != nil || gotGrp.Config["token"] != "group-secret-token" || gotGrp.Device.SecureKey != "device-secret-key" {
		t.Fatalf("failed to decrypt group: %+v err=%v", gotGrp, err)
	}
	gotSnapGrp, err := st2.GetGroup(ctx, "grp-snap")
	if err != nil || gotSnapGrp.Device.SecureKey != "snap-device-key" {
		t.Fatalf("failed to decrypt snapshot group: %+v err=%v", gotSnapGrp, err)
	}

	// 3. Re-open without key -> ErrEncryptionKeyRequired.
	stNoKey, err := New(config.StorageConfig{Driver: "sqlite", DSN: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stNoKey.Close() }()
	if _, err := stNoKey.GetConnection(ctx, "conn-1"); !errors.Is(err, ErrEncryptionKeyRequired) {
		t.Fatalf("expected ErrEncryptionKeyRequired without key, got %v", err)
	}

	// 4. Re-open with wrong key -> decryption error.
	stWrongKey, err := New(config.StorageConfig{Driver: "sqlite", DSN: dbPath, EncryptionKey: "wrong-master-key-567890"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stWrongKey.Close() }()
	if _, err := stWrongKey.GetConnection(ctx, "conn-1"); err == nil {
		t.Fatal("expected decryption error with wrong key")
	}
}

func TestAtRestEncryptionReadsLegacyPlaintext(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	ctx := context.Background()

	// Write plaintext without key.
	stPlain, err := New(config.StorageConfig{Driver: "sqlite", DSN: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := stPlain.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := stPlain.CreateConnection(ctx, &core.Connection{
		ID:     "legacy-conn",
		Name:   "Legacy",
		Driver: "modbus",
		Config: map[string]interface{}{"host": "127.0.0.1"},
	}); err != nil {
		t.Fatal(err)
	}
	_ = stPlain.Close()

	// Re-open with key: legacy plaintext reads cleanly, next save encrypts.
	stEnc, err := New(config.StorageConfig{Driver: "sqlite", DSN: dbPath, EncryptionKey: "migration-master-key-1234"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stEnc.Close() }()
	got, err := stEnc.GetConnection(ctx, "legacy-conn")
	if err != nil || got.Config["host"] != "127.0.0.1" {
		t.Fatalf("failed reading legacy plaintext row: %+v err=%v", got, err)
	}
	if err := stEnc.SaveConnection(ctx, got); err != nil {
		t.Fatal(err)
	}
	var raw string
	_ = stEnc.DB().Raw("SELECT config FROM connections WHERE id = 'legacy-conn'").Scan(&raw).Error
	if !strings.HasPrefix(raw, encryptedPrefix) {
		t.Fatalf("expected re-saved legacy row to be encrypted, got %q", raw)
	}
}
