package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/jhzhang09/jetlinks-edge/internal/auth"
	"github.com/jhzhang09/jetlinks-edge/internal/config"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := New(config.StorageConfig{
		Driver: "sqlite",
		DSN:    filepath.Join(t.TempDir(), "test.db"),
	})
	if err != nil {
		t.Fatalf("open store failed: %v", err)
	}
	if err := st.Migrate(); err != nil {
		_ = st.Close()
		t.Fatalf("migrate store failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestUserCRUDAndLastAdminProtection(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	if err := st.SeedDefaultUser("admin", "admin1234"); err != nil {
		t.Fatal(err)
	}

	users, err := st.ListUsers(ctx)
	if err != nil || len(users) != 1 {
		t.Fatalf("expected 1 seeded user, got len=%d err=%v", len(users), err)
	}

	// Duplicate username is rejected.
	err = st.CreateUser(ctx, &auth.User{
		Username:     "admin",
		PasswordHash: "hash",
		Role:         auth.RoleViewer,
	})
	if !errors.Is(err, ErrUserAlreadyExists) {
		t.Fatalf("expected ErrUserAlreadyExists, got %v", err)
	}

	// Cannot demote or delete the only admin.
	viewerRole := auth.RoleViewer
	if _, err := st.UpdateUser(ctx, "admin", &viewerRole, nil); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("expected ErrLastAdmin when demoting last admin, got %v", err)
	}
	if err := st.DeleteUser(ctx, "admin"); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("expected ErrLastAdmin when deleting last admin, got %v", err)
	}

	// Create viewer and verify initial TokenVersion.
	viewer := &auth.User{
		Username:     "operator",
		PasswordHash: "initial-hash",
		Role:         auth.RoleViewer,
	}
	if err := st.CreateUser(ctx, viewer); err != nil {
		t.Fatalf("CreateUser viewer failed: %v", err)
	}
	if viewer.ID == "" || viewer.TokenVersion != 1 {
		t.Fatalf("unexpected viewer defaults: %+v", viewer)
	}

	// Bump token version on logout.
	if err := st.BumpUserTokenVersion(ctx, viewer.ID); err != nil {
		t.Fatalf("BumpUserTokenVersion failed: %v", err)
	}
	got, err := st.GetUserByID(ctx, viewer.ID)
	if err != nil || got.TokenVersion != 2 {
		t.Fatalf("expected TokenVersion=2 after bump, got %+v err=%v", got, err)
	}

	// Promoting viewer to admin bumps TokenVersion and unlocks demoting the original admin.
	adminRole := auth.RoleAdmin
	updated, err := st.UpdateUser(ctx, viewer.ID, &adminRole, nil)
	if err != nil {
		t.Fatalf("UpdateUser promote failed: %v", err)
	}
	if updated.Role != auth.RoleAdmin || updated.TokenVersion != 3 {
		t.Fatalf("unexpected updated user after role change: %+v", updated)
	}

	// Password reset bumps TokenVersion as well.
	newHash := "reset-hash"
	updated, err = st.UpdateUser(ctx, viewer.ID, nil, &newHash)
	if err != nil || updated.TokenVersion != 4 || updated.PasswordHash != newHash {
		t.Fatalf("unexpected updated user after password reset: %+v err=%v", updated, err)
	}

	// Now deleting the original admin succeeds because another admin exists.
	if err := st.DeleteUser(ctx, "admin"); err != nil {
		t.Fatalf("DeleteUser original admin failed: %v", err)
	}
	if err := st.DeleteUser(ctx, "missing"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("expected ErrUserNotFound for missing user, got %v", err)
	}
}
