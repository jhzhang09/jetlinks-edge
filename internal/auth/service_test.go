package auth

import (
	"context"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

type memoryUserStore struct {
	users map[string]*User
}

func (m *memoryUserStore) GetUserByUsername(_ context.Context, username string) (*User, error) {
	for _, u := range m.users {
		if u.Username == username {
			cp := *u
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *memoryUserStore) GetUserByID(_ context.Context, id string) (*User, error) {
	if u, ok := m.users[id]; ok {
		cp := *u
		return &cp, nil
	}
	return nil, nil
}

func (m *memoryUserStore) UpdateUserPassword(_ context.Context, userID, passwordHash string) error {
	if u, ok := m.users[userID]; ok {
		u.PasswordHash = passwordHash
		if u.TokenVersion <= 0 {
			u.TokenVersion = 1
		}
		u.TokenVersion++
	}
	return nil
}

func TestChangePasswordRevokesPreviousTokensAndEnforcesLength(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("admin123"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryUserStore{
		users: map[string]*User{
			"admin": {ID: "admin", Username: "admin", PasswordHash: string(hash), Role: "admin", TokenVersion: 1},
		},
	}
	svc := NewService(store, "super-secret-jwt-key-1234", time.Hour, true)
	ctx := context.Background()

	oldToken, _, err := svc.Login(ctx, "admin", "admin123")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}
	if _, err := svc.Authenticate(ctx, oldToken); err != nil {
		t.Fatalf("Authenticate before change failed: %v", err)
	}
	if err := svc.ChangePassword(ctx, "admin", "admin123", "short"); err == nil {
		t.Fatal("expected short password to be rejected")
	}
	if err := svc.ChangePassword(ctx, "admin", "admin123", "stronger-pass-1"); err != nil {
		t.Fatalf("ChangePassword failed: %v", err)
	}
	if _, err := svc.Authenticate(ctx, oldToken); err == nil {
		t.Fatal("expected old token to be revoked after password change")
	}
	newToken, _, err := svc.Login(ctx, "admin", "stronger-pass-1")
	if err != nil {
		t.Fatalf("Login with new password failed: %v", err)
	}
	if _, err := svc.Authenticate(ctx, newToken); err != nil {
		t.Fatalf("Authenticate with new token failed: %v", err)
	}
}

func TestSSETicketIsSingleUse(t *testing.T) {
	svc := NewService(nil, "secret", time.Hour, false)
	ticket, err := svc.IssueSSETicket(&Claims{UserID: "u1", Username: "admin", Role: "admin", TokenVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	claims, ok := svc.ConsumeSSETicket(context.Background(), ticket)
	if !ok || claims.UserID != "u1" {
		t.Fatalf("expected valid SSE ticket, got ok=%v claims=%+v", ok, claims)
	}
	if _, ok := svc.ConsumeSSETicket(context.Background(), ticket); ok {
		t.Fatal("expected SSE ticket to be single-use")
	}
}
