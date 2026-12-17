package crypto_test

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/t1menar/daas-core/internal/platform/crypto"
)

func TestParseKey32Bytes(t *testing.T) {
	raw := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32))
	got, err := crypto.ParseKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, bytes.Repeat([]byte{0x11}, 32)) {
		t.Fatalf("ключ %x", got)
	}
}

func TestParseKeyPlaceholderZeros(t *testing.T) {
	got, err := crypto.ParseKey("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, bytes.Repeat([]byte{0}, 32)) {
		t.Fatalf("ожидались нули, получено %x", got)
	}
}

func TestParseKeyRejectsBadInput(t *testing.T) {
	cases := []string{
		"",
		"not-base64-secret",
		base64.StdEncoding.EncodeToString([]byte("short")),
		base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 31)),
		base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 33)),
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			got, err := crypto.ParseKey(raw)
			if err == nil {
				t.Fatal("ожидалась ошибка")
			}
			if got != nil {
				t.Fatal("ключ возвращён вместе с ошибкой")
			}
			if raw != "" && strings.Contains(err.Error(), raw) {
				t.Fatalf("значение в ошибке: %s", err.Error())
			}
		})
	}
}
