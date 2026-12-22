package auth

import (
	"context"
	"errors"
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

func (m *memoryUserStore) BumpUserTokenVersion(_ context.Context, userID string) error {
	if u, ok := m.users[userID]; ok {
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

func TestLogoutRevokesJWTAndSSETickets(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("strong-pass-1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryUserStore{
		users: map[string]*User{
			"u1": {ID: "u1", Username: "alice", PasswordHash: string(hash), Role: RoleAdmin, TokenVersion: 1},
			"u2": {ID: "u2", Username: "bob", PasswordHash: string(hash), Role: RoleViewer, TokenVersion: 1},
		},
	}
	svc := NewService(store, "super-secret-jwt-key-1234", time.Hour, false)
	ctx := context.Background()

	tok1, _, err := svc.Login(ctx, "alice", "strong-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	claims1, err := svc.Authenticate(ctx, tok1)
	if err != nil {
		t.Fatal(err)
	}
	ticket1, err := svc.IssueSSETicketWithLimit(claims1, 10)
	if err != nil {
		t.Fatal(err)
	}
	ticket2, err := svc.IssueSSETicketWithLimit(&Claims{UserID: "u2", Username: "bob", Role: RoleViewer, TokenVersion: 1}, 10)
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.Logout(ctx, "u1"); err != nil {
		t.Fatalf("Logout failed: %v", err)
	}
	if _, err := svc.Authenticate(ctx, tok1); err == nil {
		t.Fatal("expected JWT to be revoked after Logout")
	}
	if _, ok := svc.ConsumeSSETicket(ctx, ticket1); ok {
		t.Fatal("expected pending SSE ticket of logged-out user to be revoked")
	}
	if _, ok := svc.ConsumeSSETicket(ctx, ticket2); !ok {
		t.Fatal("expected SSE ticket of another user to stay valid")
	}
}

func TestIssueSSETicketWithLimit(t *testing.T) {
	svc := NewService(nil, "secret", time.Hour, false)
	claims := &Claims{UserID: "u1", Username: "admin", Role: RoleAdmin, TokenVersion: 1}
	t1, err := svc.IssueSSETicketWithLimit(claims, 2)
	if err != nil {
		t.Fatal(err)
	}
	t2, err := svc.IssueSSETicketWithLimit(claims, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IssueSSETicketWithLimit(claims, 2); !errors.Is(err, ErrTooManySSETickets) {
		t.Fatalf("expected ErrTooManySSETickets, got %v", err)
	}
	if _, ok := svc.ConsumeSSETicket(context.Background(), t1); !ok {
		t.Fatal("expected first ticket to remain valid")
	}
	if _, ok := svc.ConsumeSSETicket(context.Background(), t2); !ok {
		t.Fatal("expected second ticket to remain valid")
	}
}

func TestValidRoleAndValidatePassword(t *testing.T) {
	if !ValidRole(RoleAdmin) || !ValidRole(RoleViewer) {
		t.Fatal("expected admin and viewer to be valid roles")
	}
	if ValidRole("") || ValidRole("superadmin") {
		t.Fatal("expected unknown roles to be invalid")
	}
	if err := ValidatePassword("short", false); err == nil {
		t.Fatal("expected short password error")
	}
	if err := ValidatePassword("admin123", true); err == nil {
		t.Fatal("expected default password rejected in production")
	}
	if err := ValidatePassword("admin123", false); err != nil {
		t.Fatalf("expected default password allowed outside production, got %v", err)
	}
	if err := ValidatePassword("good-password-1", true); err != nil {
		t.Fatalf("expected strong password allowed, got %v", err)
	}
}
