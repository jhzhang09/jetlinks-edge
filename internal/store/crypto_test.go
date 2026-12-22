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

func TestRekeyPlaintextRotateAndDecrypt(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "rekey.db")
	ctx := context.Background()
	const (
		keyA = "first-master-encryption-key-1"
		keyB = "second-master-encryption-key-2"
	)

	// Start with plaintext database.
	stPlain, err := New(config.StorageConfig{Driver: "sqlite", DSN: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := stPlain.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := stPlain.CreateConnection(ctx, &core.Connection{
		ID: "c1", Name: "C1", Driver: "opcua", Config: map[string]interface{}{"password": "conn-password"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := stPlain.CreateNorthApp(ctx, &core.NorthApp{
		ID: "n1", Name: "N1", Type: "mqtt", Config: map[string]interface{}{"password": "north-password"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := stPlain.CreateGroup(ctx, &core.Group{
		ID: "g1", Name: "G1", ConnectionID: "c1", IntervalMs: 1000,
		Config: map[string]interface{}{"token": "group-token"},
		Device: core.DeviceConfig{ProductID: "p", DeviceID: "d", SecureKey: "dev-secret"},
	}); err != nil {
		t.Fatal(err)
	}

	// Short key rejected without mutating DB.
	if _, err := stPlain.Rekey(ctx, "short"); err == nil {
		t.Fatal("expected short key error")
	}

	// Plaintext -> keyA.
	res, err := stPlain.Rekey(ctx, keyA)
	if err != nil {
		t.Fatalf("rekey plaintext -> keyA failed: %v", err)
	}
	if res.Connections != 1 || res.NorthApps != 1 || res.Groups != 1 {
		t.Fatalf("unexpected rekey counts: %+v", res)
	}
	var rawConn, rawApp, rawGrp, rawKey string
	_ = stPlain.DB().Raw("SELECT config FROM connections WHERE id = 'c1'").Scan(&rawConn).Error
	_ = stPlain.DB().Raw("SELECT config FROM north_apps WHERE id = 'n1'").Scan(&rawApp).Error
	_ = stPlain.DB().Raw("SELECT config FROM groups WHERE id = 'g1'").Scan(&rawGrp).Error
	_ = stPlain.DB().Raw("SELECT device_secure_key FROM groups WHERE id = 'g1'").Scan(&rawKey).Error
	for label, val := range map[string]string{"conn": rawConn, "app": rawApp, "grp": rawGrp, "key": rawKey} {
		if !strings.HasPrefix(val, encryptedPrefix) {
			t.Fatalf("expected %s to be encrypted after rekey to keyA, got %q", label, val)
		}
	}
	_ = stPlain.Close()

	// keyA -> keyB.
	stA, err := New(config.StorageConfig{Driver: "sqlite", DSN: dbPath, EncryptionKey: keyA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stA.Rekey(ctx, keyB); err != nil {
		t.Fatalf("rekey keyA -> keyB failed: %v", err)
	}
	_ = stA.Close()

	// Old keyA must fail to decrypt.
	stOld, err := New(config.StorageConfig{Driver: "sqlite", DSN: dbPath, EncryptionKey: keyA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stOld.GetConnection(ctx, "c1"); err == nil {
		t.Fatal("expected old keyA to fail decryption after rotation")
	}
	_ = stOld.Close()

	// New keyB succeeds and decrypts back to plaintext.
	stB, err := New(config.StorageConfig{Driver: "sqlite", DSN: dbPath, EncryptionKey: keyB})
	if err != nil {
		t.Fatal(err)
	}
	c, err := stB.GetConnection(ctx, "c1")
	if err != nil || c.Config["password"] != "conn-password" {
		t.Fatalf("keyB read connection failed: %+v err=%v", c, err)
	}
	a, err := stB.GetNorthApp(ctx, "n1")
	if err != nil || a.Config["password"] != "north-password" {
		t.Fatalf("keyB read north app failed: %+v err=%v", a, err)
	}
	g, err := stB.GetGroup(ctx, "g1")
	if err != nil || g.Config["token"] != "group-token" || g.Device.SecureKey != "dev-secret" {
		t.Fatalf("keyB read group failed: %+v err=%v", g, err)
	}
	if _, err := stB.Rekey(ctx, ""); err != nil {
		t.Fatalf("rekey keyB -> plaintext failed: %v", err)
	}
	_ = stB.DB().Raw("SELECT config FROM connections WHERE id = 'c1'").Scan(&rawConn).Error
	_ = stB.DB().Raw("SELECT device_secure_key FROM groups WHERE id = 'g1'").Scan(&rawKey).Error
	if strings.HasPrefix(rawConn, encryptedPrefix) || strings.HasPrefix(rawKey, encryptedPrefix) {
		t.Fatalf("expected plaintext after decrypt rekey, got conn=%q key=%q", rawConn, rawKey)
	}
	_ = stB.Close()

	stDecrypted, err := New(config.StorageConfig{Driver: "sqlite", DSN: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stDecrypted.Close() }()
	g2, err := stDecrypted.GetGroup(ctx, "g1")
	if err != nil || g2.Device.SecureKey != "dev-secret" {
		t.Fatalf("failed reading decrypted group without key: %+v err=%v", g2, err)
	}
}
