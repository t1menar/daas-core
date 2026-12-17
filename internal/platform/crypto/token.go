// Package crypto шифрует deploy-токен тенанта AES-256-GCM.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"

	"github.com/google/uuid"
)

const (
	// VersionPrevious это ключ DAAS_TOKEN_ENCRYPTION_KEY_PREVIOUS. В колонку его не пишут.
	VersionPrevious = 0
	// VersionCurrent это ключ DAAS_TOKEN_ENCRYPTION_KEY. Encrypt всегда возвращает её.
	VersionCurrent = 1

	formatPrefix = "v1:"
	nonceSize    = 12
	tagSize      = 16
)

// ErrKey значит, что строка не является base64 из 32 байт или длина ключа не 32.
var ErrKey = errors.New("некорректный ключ")

// ErrKeyMissing значит, что ключа запрошенной версии нет. Клиенту API этот код не отдают.
var ErrKeyMissing = errors.New("ключ версии не задан")

// ErrDecrypt значит, что префикс, tag или AAD не сошлись.
var ErrDecrypt = errors.New("не удалось расшифровать")

// Cipher держит текущий и предыдущий ключи. Предыдущий может отсутствовать.
type Cipher struct {
	current  []byte
	previous []byte
}

// ParseKey декодирует base64-ключ AES-256 в 32 байта.
// Текст ошибки не содержит исходную строку.
func ParseKey(raw string) ([]byte, error) {
	buf, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(buf) != 32 {
		return nil, ErrKey
	}
	out := make([]byte, 32)
	copy(out, buf)
	return out, nil
}

// New копирует ключи. previous == nil значит, что предыдущего ключа нет.
func New(current, previous []byte) (*Cipher, error) {
	cur, err := copyKey(current, true)
	if err != nil {
		return nil, err
	}
	prev, err := copyKey(previous, false)
	if err != nil {
		return nil, err
	}
	return &Cipher{current: cur, previous: prev}, nil
}

// HasPrevious сообщает, задан ли ключ версии 0.
func (c *Cipher) HasPrevious() bool {
	return c != nil && len(c.previous) == 32
}

// Encrypt пишет формат v1: и версию ключа 1. AAD - 16 байт UUID, nonce - 12 байт из crypto/rand.
func (c *Cipher) Encrypt(tenantID uuid.UUID, plaintext string) (string, int, error) {
	gcm, err := c.gcm(VersionCurrent)
	if err != nil {
		return "", 0, err
	}
	nonce := make([]byte, nonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", 0, ErrDecrypt
	}
	sealed := gcm.Seal(nil, nonce, []byte(plaintext), tenantID[:])
	payload := make([]byte, 0, len(nonce)+len(sealed))
	payload = append(payload, nonce...)
	payload = append(payload, sealed...)
	return formatPrefix + base64.StdEncoding.EncodeToString(payload), VersionCurrent, nil
}

// Decrypt проверяет префикс v1:. version 1 берёт текущий ключ, 0 - предыдущий.
func (c *Cipher) Decrypt(tenantID uuid.UUID, ciphertext string, version int) (string, error) {
	gcm, err := c.gcm(version)
	if err != nil {
		return "", err
	}
	if len(ciphertext) <= len(formatPrefix) || ciphertext[:len(formatPrefix)] != formatPrefix {
		return "", ErrDecrypt
	}
	raw, err := base64.StdEncoding.DecodeString(ciphertext[len(formatPrefix):])
	if err != nil || len(raw) < nonceSize+tagSize {
		return "", ErrDecrypt
	}
	plain, err := gcm.Open(nil, raw[:nonceSize], raw[nonceSize:], tenantID[:])
	if err != nil {
		return "", ErrDecrypt
	}
	return string(plain), nil
}

func (c *Cipher) gcm(version int) (cipher.AEAD, error) {
	key, err := c.key(version)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrKey
	}
	aead, err := cipher.NewGCM(block)
	if err != nil || aead.NonceSize() != nonceSize {
		return nil, ErrDecrypt
	}
	return aead, nil
}

func (c *Cipher) key(version int) ([]byte, error) {
	if c == nil {
		return nil, ErrKeyMissing
	}
	switch version {
	case VersionCurrent:
		if len(c.current) != 32 {
			return nil, ErrKeyMissing
		}
		return c.current, nil
	case VersionPrevious:
		if len(c.previous) != 32 {
			return nil, ErrKeyMissing
		}
		return c.previous, nil
	default:
		return nil, ErrKeyMissing
	}
}

func copyKey(key []byte, required bool) ([]byte, error) {
	if len(key) == 0 {
		if required {
			return nil, ErrKey
		}
		return nil, nil
	}
	if len(key) != 32 {
		return nil, ErrKey
	}
	out := make([]byte, 32)
	copy(out, key)
	return out, nil
}
