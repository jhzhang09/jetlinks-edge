package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"

	"gorm.io/gorm"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

const encryptedPrefix = "enc:v1:"

// ErrEncryptionKeyRequired 表示数据库存在加密配置字段但未提供 storage.encryption_key。
var ErrEncryptionKeyRequired = errors.New("database contains encrypted configuration but storage.encryption_key is not set")

// RekeyResult 描述一次加密密钥轮换或迁移更新的记录数量。
type RekeyResult struct {
	Connections int
	NorthApps   int
	Groups      int
}

type secretBox struct {
	aead cipher.AEAD
}

func newSecretBox(passphrase string) (*secretBox, error) {
	if strings.TrimSpace(passphrase) == "" {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(passphrase))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, fmt.Errorf("init storage cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init storage gcm: %w", err)
	}
	return &secretBox{aead: aead}, nil
}

func (b *secretBox) encrypt(plaintext string) (string, error) {
	if b == nil || plaintext == "" {
		return plaintext, nil
	}
	if strings.HasPrefix(plaintext, encryptedPrefix) {
		return plaintext, nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := b.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return encryptedPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func (b *secretBox) decrypt(raw string) (string, error) {
	if !strings.HasPrefix(raw, encryptedPrefix) {
		return raw, nil
	}
	if b == nil {
		return "", ErrEncryptionKeyRequired
	}
	encoded := strings.TrimPrefix(raw, encryptedPrefix)
	payload, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode encrypted configuration: %w", err)
	}
	nonceSize := b.aead.NonceSize()
	if len(payload) < nonceSize {
		return "", errors.New("encrypted configuration payload is truncated")
	}
	nonce, ciphertext := payload[:nonceSize], payload[nonceSize:]
	plain, err := b.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt configuration failed (check storage.encryption_key): %w", err)
	}
	return string(plain), nil
}

func (s *Store) encryptConfig(plaintext string) (string, error) {
	if s == nil || s.cipher == nil {
		return plaintext, nil
	}
	return s.cipher.encrypt(plaintext)
}

func (s *Store) decryptConfig(raw string) (string, error) {
	if s == nil {
		return raw, nil
	}
	return s.cipher.decrypt(raw)
}

// Rekey 在单事务内将所有受加密保护的配置字段从当前密钥重新加密为 newEncryptionKey。
// 当 newEncryptionKey 为空时，将把密文解密回明文；非空时长度至少为 16 字符。
func (s *Store) Rekey(ctx context.Context, newEncryptionKey string) (RekeyResult, error) {
	var res RekeyResult
	if strings.TrimSpace(newEncryptionKey) != "" && len(newEncryptionKey) < 16 {
		return res, errors.New("new encryption key must be at least 16 characters when set")
	}
	nextBox, err := newSecretBox(newEncryptionKey)
	if err != nil {
		return res, err
	}

	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var conns []core.Connection
		if err := tx.Find(&conns).Error; err != nil {
			return err
		}
		for i := range conns {
			orig := conns[i].ConfigJSON
			plain, err := s.cipher.decrypt(orig)
			if err != nil {
				return fmt.Errorf("decrypt connection %s: %w", conns[i].ID, err)
			}
			updated, err := nextBox.encrypt(plain)
			if err != nil {
				return fmt.Errorf("encrypt connection %s: %w", conns[i].ID, err)
			}
			if updated != orig {
				if err := tx.Model(&core.Connection{}).Where("id = ?", conns[i].ID).UpdateColumn("config", updated).Error; err != nil {
					return err
				}
				res.Connections++
			}
		}

		var apps []core.NorthApp
		if err := tx.Find(&apps).Error; err != nil {
			return err
		}
		for i := range apps {
			orig := apps[i].ConfigJSON
			plain, err := s.cipher.decrypt(orig)
			if err != nil {
				return fmt.Errorf("decrypt north app %s: %w", apps[i].ID, err)
			}
			updated, err := nextBox.encrypt(plain)
			if err != nil {
				return fmt.Errorf("encrypt north app %s: %w", apps[i].ID, err)
			}
			if updated != orig {
				if err := tx.Model(&core.NorthApp{}).Where("id = ?", apps[i].ID).UpdateColumn("config", updated).Error; err != nil {
					return err
				}
				res.NorthApps++
			}
		}

		var groups []core.Group
		if err := tx.Find(&groups).Error; err != nil {
			return err
		}
		for i := range groups {
			origCfg := groups[i].ConfigJSON
			origKey := groups[i].Device.SecureKey
			plainCfg, err := s.cipher.decrypt(origCfg)
			if err != nil {
				return fmt.Errorf("decrypt group %s config: %w", groups[i].ID, err)
			}
			plainKey, err := s.cipher.decrypt(origKey)
			if err != nil {
				return fmt.Errorf("decrypt group %s secureKey: %w", groups[i].ID, err)
			}
			nextCfg, err := nextBox.encrypt(plainCfg)
			if err != nil {
				return fmt.Errorf("encrypt group %s config: %w", groups[i].ID, err)
			}
			nextKey, err := nextBox.encrypt(plainKey)
			if err != nil {
				return fmt.Errorf("encrypt group %s secureKey: %w", groups[i].ID, err)
			}
			if nextCfg != origCfg || nextKey != origKey {
				if err := tx.Model(&core.Group{}).Where("id = ?", groups[i].ID).Updates(map[string]interface{}{
					"config":            nextCfg,
					"device_secure_key": nextKey,
				}).Error; err != nil {
					return err
				}
				res.Groups++
			}
		}
		return nil
	})
	if err != nil {
		return RekeyResult{}, err
	}
	s.mu.Lock()
	s.cipher = nextBox
	s.mu.Unlock()
	return res, nil
}
