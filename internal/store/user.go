package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/jhzhang09/jetlinks-edge/internal/auth"
)

var (
	// ErrUserNotFound 表示指定用户不存在。
	ErrUserNotFound = errors.New("user not found")
	// ErrUserAlreadyExists 表示用户名已被占用。
	ErrUserAlreadyExists = errors.New("username already exists")
	// ErrLastAdmin 表示不能删除或降级系统最后一个管理员账号。
	ErrLastAdmin = errors.New("cannot remove or demote the last admin user")
)

// ListUsers 按创建时间和用户名列出所有用户（不含密码哈希与令牌版本）。
func (s *Store) ListUsers(ctx context.Context) ([]*auth.User, error) {
	var users []User
	if err := s.db.WithContext(ctx).Order("created_at asc, username asc").Find(&users).Error; err != nil {
		return nil, err
	}
	out := make([]*auth.User, 0, len(users))
	for i := range users {
		out = append(out, toAuthUser(&users[i]))
	}
	return out, nil
}

// CreateUser 创建新用户；若用户名已存在则返回 ErrUserAlreadyExists。
func (s *Store) CreateUser(ctx context.Context, u *auth.User) error {
	if u == nil {
		return errors.New("user cannot be nil")
	}
	u.Username = strings.TrimSpace(u.Username)
	if u.Username == "" {
		return errors.New("username is required")
	}
	if u.ID == "" {
		u.ID = uuid.NewString()
	}
	if u.TokenVersion <= 0 {
		u.TokenVersion = 1
	}
	now := time.Now()
	if u.CreatedAt.IsZero() {
		u.CreatedAt = now
	}
	u.UpdatedAt = now

	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&User{}).Where("username = ?", u.Username).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return ErrUserAlreadyExists
		}
		record := fromAuthUser(u)
		if err := tx.Create(record).Error; err != nil {
			return err
		}
		u.CreatedAt = record.CreatedAt
		u.UpdatedAt = record.UpdatedAt
		return nil
	})
}

// UpdateUser 更新用户角色和/或密码哈希。
// 当角色发生变化或密码被重置时，会递增 TokenVersion 以立即吊销旧令牌；并阻止降级最后一个管理员。
func (s *Store) UpdateUser(ctx context.Context, userID string, role *string, passwordHash *string) (*auth.User, error) {
	var updated *auth.User
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var u User
		if err := tx.First(&u, "id = ?", userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		updates := map[string]interface{}{
			"updated_at": time.Now(),
		}
		bumpVersion := false
		if role != nil {
			newRole := strings.TrimSpace(*role)
			if u.Role == auth.RoleAdmin && newRole != auth.RoleAdmin {
				var adminCount int64
				if err := tx.Model(&User{}).Where("role = ?", auth.RoleAdmin).Count(&adminCount).Error; err != nil {
					return err
				}
				if adminCount <= 1 {
					return ErrLastAdmin
				}
			}
			if newRole != u.Role {
				updates["role"] = newRole
				bumpVersion = true
			}
		}
		if passwordHash != nil && *passwordHash != "" {
			updates["password_hash"] = *passwordHash
			bumpVersion = true
		}
		if bumpVersion {
			nextVersion := u.TokenVersion + 1
			if nextVersion < 2 {
				nextVersion = 2
			}
			updates["token_version"] = nextVersion
		}
		if err := tx.Model(&User{}).Where("id = ?", userID).Updates(updates).Error; err != nil {
			return err
		}
		var out User
		if err := tx.First(&out, "id = ?", userID).Error; err != nil {
			return err
		}
		updated = toAuthUser(&out)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// DeleteUser 删除指定用户；阻止删除最后一个管理员账号。
func (s *Store) DeleteUser(ctx context.Context, userID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var u User
		if err := tx.First(&u, "id = ?", userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		if u.Role == auth.RoleAdmin {
			var adminCount int64
			if err := tx.Model(&User{}).Where("role = ?", auth.RoleAdmin).Count(&adminCount).Error; err != nil {
				return err
			}
			if adminCount <= 1 {
				return ErrLastAdmin
			}
		}
		return tx.Delete(&User{}, "id = ?", userID).Error
	})
}
