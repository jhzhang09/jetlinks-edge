// Package auth 提供独立于持久化层的用户认证、JWT 签发/吊销与一次性 SSE Ticket 服务。
package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	RoleAdmin  = "admin"
	RoleViewer = "viewer"

	minPasswordLength = 8
	sseTicketTTL      = 30 * time.Second
	maxSSETickets     = 1024
)

// ErrTooManySSETickets 表示待消费的 SSE 一次性票据数量已达上限。
var ErrTooManySSETickets = errors.New("too many pending stream tickets")

// ValidRole 校验用户角色是否为受支持的值（admin / viewer）。
func ValidRole(role string) bool {
	return role == RoleAdmin || role == RoleViewer
}

// ValidatePassword 校验密码长度及生产环境弱口令限制。
func ValidatePassword(password string, production bool) error {
	if len(password) < minPasswordLength {
		return fmt.Errorf("password must be at least %d characters", minPasswordLength)
	}
	if production && password == "admin123" {
		return errors.New("default password is not allowed in production mode")
	}
	return nil
}

// HashPassword 使用 bcrypt 对明文密码进行哈希。
func HashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// User 认证领域用户模型。
type User struct {
	ID           string    `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	TokenVersion int       `json:"-"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// Claims JWT 负载，包含 TokenVersion 以支持修改密码/登出后立即吊销历史令牌。
type Claims struct {
	UserID       string `json:"uid"`
	Username     string `json:"username"`
	Role         string `json:"role"`
	TokenVersion int    `json:"tv,omitempty"`
	jwt.RegisteredClaims
}

// UserStore 定义鉴权服务所需的最小用户仓储接口。
type UserStore interface {
	GetUserByUsername(ctx context.Context, username string) (*User, error)
	GetUserByID(ctx context.Context, id string) (*User, error)
	UpdateUserPassword(ctx context.Context, userID, passwordHash string) error
	BumpUserTokenVersion(ctx context.Context, userID string) error
}

type sseTicket struct {
	claims    *Claims
	expiresAt time.Time
}

// Service 管理登录签发、令牌校验、登出吊销与修改密码。
type Service struct {
	users      UserStore
	jwtSecret  string
	tokenTTL   time.Duration
	production bool

	ticketMu sync.Mutex
	tickets  map[string]sseTicket
}

// NewService 创建认证服务。
func NewService(users UserStore, jwtSecret string, tokenTTL time.Duration, production bool) *Service {
	if tokenTTL <= 0 {
		tokenTTL = 24 * time.Hour
	}
	return &Service{
		users:      users,
		jwtSecret:  jwtSecret,
		tokenTTL:   tokenTTL,
		production: production,
		tickets:    make(map[string]sseTicket),
	}
}

// Login 校验账号密码并签发 JWT。
func (s *Service) Login(ctx context.Context, username, password string) (string, *User, error) {
	if s.users == nil {
		return "", nil, errors.New("user store unavailable")
	}
	u, err := s.users.GetUserByUsername(ctx, username)
	if err != nil || u == nil {
		return "", nil, errors.New("invalid username or password")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return "", nil, errors.New("invalid username or password")
	}
	tokenVersion := u.TokenVersion
	if tokenVersion <= 0 {
		tokenVersion = 1
	}
	claims := Claims{
		UserID:       u.ID,
		Username:     u.Username,
		Role:         u.Role,
		TokenVersion: tokenVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(s.tokenTTL)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}
	tk := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	token, err := tk.SignedString([]byte(s.jwtSecret))
	if err != nil {
		return "", nil, err
	}
	return token, u, nil
}

// ParseToken 仅解析并校验 JWT 签名和有效期。
func (s *Service) ParseToken(tokenStr string) (*Claims, error) {
	tk, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(t *jwt.Token) (interface{}, error) {
		if t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, fmt.Errorf("unexpected signing method: %s", t.Method.Alg())
		}
		return []byte(s.jwtSecret), nil
	})
	if err != nil {
		return nil, err
	}
	if c, ok := tk.Claims.(*Claims); ok && tk.Valid {
		return c, nil
	}
	return nil, errors.New("invalid token")
}

// Authenticate 解析 JWT 并校验服务端 TokenVersion，确保密码修改/登出后旧令牌立即失效。
func (s *Service) Authenticate(ctx context.Context, tokenStr string) (*Claims, error) {
	claims, err := s.ParseToken(tokenStr)
	if err != nil {
		return nil, err
	}
	if s.users == nil {
		return claims, nil
	}
	u, err := s.users.GetUserByID(ctx, claims.UserID)
	if err != nil || u == nil {
		return nil, errors.New("user not found")
	}
	currentVersion := u.TokenVersion
	if currentVersion <= 0 {
		currentVersion = 1
	}
	tokenVersion := claims.TokenVersion
	if tokenVersion <= 0 {
		tokenVersion = 1
	}
	if tokenVersion != currentVersion {
		return nil, errors.New("token revoked")
	}
	return claims, nil
}

// Logout 在服务端递增用户的 TokenVersion 并清理其尚未消费的 SSE 票据，实现立即吊销。
func (s *Service) Logout(ctx context.Context, userID string) error {
	if s.users == nil {
		return errors.New("user store unavailable")
	}
	if userID == "" {
		return errors.New("user id required")
	}
	if err := s.users.BumpUserTokenVersion(ctx, userID); err != nil {
		return err
	}
	s.RevokeUserSSETickets(userID)
	return nil
}

// RevokeUserSSETickets 清除指定用户所有未消费的 SSE 一次性票据。
func (s *Service) RevokeUserSSETickets(userID string) {
	if userID == "" {
		return
	}
	s.ticketMu.Lock()
	for id, entry := range s.tickets {
		if entry.claims != nil && entry.claims.UserID == userID {
			delete(s.tickets, id)
		}
	}
	s.ticketMu.Unlock()
}

// ChangePassword 校验密码强度与旧密码，更新哈希并递增 TokenVersion 使旧令牌失效。
func (s *Service) ChangePassword(ctx context.Context, userID, oldPassword, newPassword string) error {
	if s.users == nil {
		return errors.New("user store unavailable")
	}
	if err := ValidatePassword(newPassword, s.production); err != nil {
		return fmt.Errorf("new %w", err)
	}
	if oldPassword == newPassword {
		return errors.New("new password must differ from old password")
	}
	u, err := s.users.GetUserByID(ctx, userID)
	if err != nil || u == nil {
		return errors.New("user not found")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(oldPassword)); err != nil {
		return errors.New("invalid old password")
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	if err := s.users.UpdateUserPassword(ctx, userID, hash); err != nil {
		return err
	}
	s.RevokeUserSSETickets(userID)
	return nil
}

// IssueSSETicket 生成短时效一次性 SSE 票据，避免把长效 JWT 暴露在 URL 查询参数中。
func (s *Service) IssueSSETicket(claims *Claims) (string, error) {
	return s.issueSSETicket(claims, maxSSETickets, true)
}

// IssueSSETicketWithLimit 生成短时效一次性 SSE 票据，达到 maxPending 上限时直接返回 ErrTooManySSETickets。
func (s *Service) IssueSSETicketWithLimit(claims *Claims, maxPending int) (string, error) {
	if maxPending <= 0 {
		maxPending = maxSSETickets
	}
	return s.issueSSETicket(claims, maxPending, false)
}

func (s *Service) issueSSETicket(claims *Claims, limit int, evictOldest bool) (string, error) {
	if claims == nil {
		return "", errors.New("claims required")
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	ticket := hex.EncodeToString(raw)
	now := time.Now()

	s.ticketMu.Lock()
	defer s.ticketMu.Unlock()
	for id, entry := range s.tickets {
		if !now.Before(entry.expiresAt) {
			delete(s.tickets, id)
		}
	}
	if len(s.tickets) >= limit {
		if !evictOldest {
			return "", ErrTooManySSETickets
		}
		var oldestID string
		var oldestExp time.Time
		for id, entry := range s.tickets {
			if oldestID == "" || entry.expiresAt.Before(oldestExp) {
				oldestID = id
				oldestExp = entry.expiresAt
			}
		}
		if oldestID != "" {
			delete(s.tickets, oldestID)
		}
	}
	copyClaims := *claims
	s.tickets[ticket] = sseTicket{
		claims:    &copyClaims,
		expiresAt: now.Add(sseTicketTTL),
	}
	return ticket, nil
}

// ConsumeSSETicket 消费一次性 SSE 票据并核验 TokenVersion 是否仍然有效。
func (s *Service) ConsumeSSETicket(ctx context.Context, ticket string) (*Claims, bool) {
	if ticket == "" {
		return nil, false
	}
	now := time.Now()
	s.ticketMu.Lock()
	entry, ok := s.tickets[ticket]
	if ok {
		delete(s.tickets, ticket)
	}
	s.ticketMu.Unlock()
	if !ok || !now.Before(entry.expiresAt) || entry.claims == nil {
		return nil, false
	}
	if s.users != nil {
		u, err := s.users.GetUserByID(ctx, entry.claims.UserID)
		if err != nil || u == nil {
			return nil, false
		}
		currentVersion := u.TokenVersion
		if currentVersion <= 0 {
			currentVersion = 1
		}
		tokenVersion := entry.claims.TokenVersion
		if tokenVersion <= 0 {
			tokenVersion = 1
		}
		if tokenVersion != currentVersion {
			return nil, false
		}
	}
	return entry.claims, true
}
