package crypto

import (
	"encoding/base64"
	"errors"
)

// ErrKey значит, что строка не является base64 из 32 байт.
var ErrKey = errors.New("некорректный ключ")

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
