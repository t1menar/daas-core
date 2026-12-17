package crypto_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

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

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key := bytes.Repeat([]byte{0x21}, 32)
	box, err := crypto.New(key, nil)
	if err != nil {
		t.Fatal(err)
	}
	tenant := uuid.MustParse("11111111-1111-4111-8111-111111111111")
	const plain = "sample-token"
	first, version, err := box.Encrypt(tenant, plain)
	if err != nil {
		t.Fatal(err)
	}
	second, version2, err := box.Encrypt(tenant, plain)
	if err != nil {
		t.Fatal(err)
	}
	if version != crypto.VersionCurrent || version2 != crypto.VersionCurrent {
		t.Fatalf("версии %d %d", version, version2)
	}
	if !strings.HasPrefix(first, "v1:") || !strings.HasPrefix(second, "v1:") {
		t.Fatalf("префикс %q %q", first, second)
	}
	if first == second {
		t.Fatal("nonce повторился")
	}
	if strings.Contains(first, plain) || strings.Contains(second, plain) {
		t.Fatal("plaintext в ciphertext")
	}
	assertPayload(t, first, plain)
	got, err := box.Decrypt(tenant, first, crypto.VersionCurrent)
	if err != nil {
		t.Fatal(err)
	}
	if got != plain {
		t.Fatalf("plaintext %q", got)
	}
	if _, err := box.Decrypt(tenant, first, crypto.VersionPrevious); !errors.Is(err, crypto.ErrKeyMissing) {
		t.Fatalf("без предыдущего ключа: %v", err)
	}
}

func TestDecryptRejectsTamperedTag(t *testing.T) {
	box := mustBox(t, bytes.Repeat([]byte{0x22}, 32), nil)
	tenant := uuid.MustParse("22222222-2222-4222-8222-222222222222")
	ct, _, err := box.Encrypt(tenant, "sample-token")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ct, "v1:"))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 0x01
	tampered := "v1:" + base64.StdEncoding.EncodeToString(raw)
	_, err = box.Decrypt(tenant, tampered, crypto.VersionCurrent)
	if !errors.Is(err, crypto.ErrDecrypt) {
		t.Fatalf("подмена tag: %v", err)
	}
	assertNoSecret(t, err, "sample-token", ct, tampered)
}

func TestDecryptRejectsForeignTenantAAD(t *testing.T) {
	box := mustBox(t, bytes.Repeat([]byte{0x23}, 32), nil)
	owner := uuid.MustParse("33333333-3333-4333-8333-333333333333")
	other := uuid.MustParse("44444444-4444-4444-8444-444444444444")
	ct, _, err := box.Encrypt(owner, "sample-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := box.Decrypt(other, ct, crypto.VersionCurrent); !errors.Is(err, crypto.ErrDecrypt) {
		t.Fatalf("чужой tenant: %v", err)
	}
	got, err := box.Decrypt(owner, ct, crypto.VersionCurrent)
	if err != nil || got != "sample-token" {
		t.Fatalf("владелец %q %v", got, err)
	}
}

func TestRotationDecryptsWithPreviousKey(t *testing.T) {
	oldKey := bytes.Repeat([]byte{0x31}, 32)
	newKey := bytes.Repeat([]byte{0x32}, 32)
	oldBox := mustBox(t, oldKey, nil)
	tenant := uuid.MustParse("55555555-5555-4555-8555-555555555555")
	ct, version, err := oldBox.Encrypt(tenant, "sample-token")
	if err != nil {
		t.Fatal(err)
	}
	if version != crypto.VersionCurrent || !strings.HasPrefix(ct, "v1:") {
		t.Fatalf("старая запись %d %q", version, ct)
	}
	rotated := mustBox(t, newKey, oldKey)
	if !rotated.HasPrevious() {
		t.Fatal("предыдущий ключ не сохранён")
	}
	if _, err := rotated.Decrypt(tenant, ct, crypto.VersionCurrent); !errors.Is(err, crypto.ErrDecrypt) {
		t.Fatalf("текущий ключ открыл старый ciphertext: %v", err)
	}
	plain, err := rotated.Decrypt(tenant, ct, crypto.VersionPrevious)
	if err != nil || plain != "sample-token" {
		t.Fatalf("предыдущий ключ %q %v", plain, err)
	}
	rewritten, version, err := rotated.Encrypt(tenant, plain)
	if err != nil {
		t.Fatal(err)
	}
	if version != crypto.VersionCurrent || !strings.HasPrefix(rewritten, "v1:") || rewritten == ct {
		t.Fatalf("перешифровка %d %q", version, rewritten)
	}
	got, err := rotated.Decrypt(tenant, rewritten, crypto.VersionCurrent)
	if err != nil || got != "sample-token" {
		t.Fatalf("новый ключ %q %v", got, err)
	}
	if _, err := rotated.Decrypt(tenant, rewritten, crypto.VersionPrevious); !errors.Is(err, crypto.ErrDecrypt) {
		t.Fatalf("старый ключ открыл новый ciphertext: %v", err)
	}
}

func TestDecryptRejectsBadPrefixAndVersion(t *testing.T) {
	box := mustBox(t, bytes.Repeat([]byte{0x41}, 32), bytes.Repeat([]byte{0x42}, 32))
	tenant := uuid.MustParse("66666666-6666-4666-8666-666666666666")
	ct, _, err := box.Encrypt(tenant, "sample-token")
	if err != nil {
		t.Fatal(err)
	}
	cases := []string{
		"",
		"v1",
		"v2:" + strings.TrimPrefix(ct, "v1:"),
		"v1:",
		"v1:not-base64",
		"v1:" + base64.StdEncoding.EncodeToString([]byte("short")),
	}
	for _, item := range cases {
		if _, err := box.Decrypt(tenant, item, crypto.VersionCurrent); !errors.Is(err, crypto.ErrDecrypt) {
			t.Fatalf("ciphertext %q: %v", item, err)
		}
	}
	_, err = box.Decrypt(tenant, ct, 2)
	if !errors.Is(err, crypto.ErrKeyMissing) {
		t.Fatalf("версия 2: %v", err)
	}
	assertNoSecret(t, err, "sample-token", ct)
}

func TestNewRejectsInvalidKey(t *testing.T) {
	valid := bytes.Repeat([]byte{0x51}, 32)
	if _, err := crypto.New(nil, nil); !errors.Is(err, crypto.ErrKey) {
		t.Fatalf("пустой текущий: %v", err)
	}
	if _, err := crypto.New(valid[:31], nil); !errors.Is(err, crypto.ErrKey) {
		t.Fatalf("короткий текущий: %v", err)
	}
	if _, err := crypto.New(valid, valid[:16]); !errors.Is(err, crypto.ErrKey) {
		t.Fatalf("короткий предыдущий: %v", err)
	}
	owned := append([]byte(nil), valid...)
	box, err := crypto.New(owned, nil)
	if err != nil {
		t.Fatal(err)
	}
	owned[0] = 0
	tenant := uuid.MustParse("77777777-7777-4777-8777-777777777777")
	ct, _, err := box.Encrypt(tenant, "sample-token")
	if err != nil {
		t.Fatal(err)
	}
	fresh := mustBox(t, bytes.Repeat([]byte{0x51}, 32), nil)
	got, err := fresh.Decrypt(tenant, ct, crypto.VersionCurrent)
	if err != nil || got != "sample-token" {
		t.Fatalf("копия ключа %q %v", got, err)
	}
}

func mustBox(t *testing.T, current, previous []byte) *crypto.Cipher {
	t.Helper()
	box, err := crypto.New(current, previous)
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func assertPayload(t *testing.T, ciphertext, plain string) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, "v1:"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 12+len(plain)+16 {
		t.Fatalf("длина nonce|ciphertext|tag %d", len(raw))
	}
}

func assertNoSecret(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	text := err.Error()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("секрет в ошибке %q", text)
		}
	}
}
