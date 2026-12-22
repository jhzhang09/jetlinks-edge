package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const encryptedPrefix = "enc:v1:"

// ErrEncryptionKeyRequired 表示数据库存在加密配置字段但未提供 storage.encryption_key。
var ErrEncryptionKeyRequired = errors.New("database contains encrypted configuration but storage.encryption_key is not set")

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
