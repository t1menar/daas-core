package identity_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/identity"
	"github.com/t1menar/daas-core/internal/platform/crypto"
	"github.com/t1menar/daas-core/internal/platform/httpx"
	"github.com/t1menar/daas-core/internal/platform/log"
)

func TestACCore005EncryptsOnCreate(t *testing.T) {
	key := bytes.Repeat([]byte{0x61}, 32)
	box := mustCipher(t, key, nil)
	store := newMem()
	svc := identity.NewService(store, box)
	tenant, err := svc.CreateTenant(context.Background(), "  shop  ", "  sample-token  ")
	if err != nil {
		t.Fatal(err)
	}
	if tenant.Name != "shop" || !tenant.DeployTokenSet {
		t.Fatalf("тенант %+v", tenant)
	}
	ct, ver, ok := store.snapshot(tenant.ID)
	if !ok || ver != crypto.VersionCurrent || !strings.HasPrefix(ct, "v1:") {
		t.Fatalf("колонка %q версия %d", ct, ver)
	}
	if strings.Contains(ct, "sample-token") {
		t.Fatal("plaintext в ciphertext")
	}
	got, err := box.Decrypt(tenant.ID, ct, ver)
	if err != nil || got != "sample-token" {
		t.Fatalf("расшифровка %q %v", got, err)
	}
	if _, err := box.Decrypt(uuid.New(), ct, ver); !errors.Is(err, crypto.ErrDecrypt) {
		t.Fatalf("чужой AAD: %v", err)
	}
	view, err := svc.GetTenant(context.Background(), tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.DeployTokenSet != true || view.Name != "shop" {
		t.Fatalf("чтение %+v", view)
	}
}

func TestCreateWithoutTokenStoresNull(t *testing.T) {
	box := mustCipher(t, bytes.Repeat([]byte{0x62}, 32), nil)
	store := newMem()
	svc := identity.NewService(store, box)
	tenant, err := svc.CreateTenant(context.Background(), "shop", "   ")
	if err != nil {
		t.Fatal(err)
	}
	if tenant.DeployTokenSet {
		t.Fatal("пустой токен записан")
	}
	if _, _, ok := store.snapshot(tenant.ID); ok {
		t.Fatal("ciphertext не пуст")
	}
	token, err := svc.GitCredential(context.Background(), tenant.ID)
	if err != nil || token != nil {
		t.Fatalf("token %v err %v", token, err)
	}
}

func TestCreateRejectsBlankName(t *testing.T) {
	store := newMem()
	svc := identity.NewService(store, mustCipher(t, bytes.Repeat([]byte{0x63}, 32), nil))
	_, err := svc.CreateTenant(context.Background(), "   ", "sample-token")
	assertCode(t, err, "VALIDATION_ERROR")
	if len(store.rows) != 0 {
		t.Fatal("строка создана")
	}
}

func TestCreateRejectsLongName(t *testing.T) {
	store := newMem()
	svc := identity.NewService(store, mustCipher(t, bytes.Repeat([]byte{0x64}, 32), nil))
	_, err := svc.CreateTenant(context.Background(), strings.Repeat("я", 121), "")
	assertCode(t, err, "VALIDATION_ERROR")
}

func TestCreateConflict(t *testing.T) {
	store := newMem()
	svc := identity.NewService(store, mustCipher(t, bytes.Repeat([]byte{0x65}, 32), nil))
	if _, err := svc.CreateTenant(context.Background(), "shop", ""); err != nil {
		t.Fatal(err)
	}
	_, err := svc.CreateTenant(context.Background(), "shop", "")
	assertCode(t, err, "CONFLICT")
}

func TestGetUnknownTenant(t *testing.T) {
	svc := identity.NewService(newMem(), mustCipher(t, bytes.Repeat([]byte{0x66}, 32), nil))
	_, err := svc.GetTenant(context.Background(), uuid.New())
	assertCode(t, err, "TENANT_NOT_FOUND")
}

func TestStoreFailureHidesDriverText(t *testing.T) {
	store := newMem()
	store.fail = errors.New("postgres://daas:pwcore@127.0.0.1/db ciphertext sample-token")
	svc := identity.NewService(store, mustCipher(t, bytes.Repeat([]byte{0x67}, 32), nil))
	_, err := svc.CreateTenant(context.Background(), "shop", "sample-token")
	assertCode(t, err, "INTERNAL")
	if strings.Contains(err.Error(), "pwcore") || strings.Contains(err.Error(), "sample-token") {
		t.Fatalf("секрет в ошибке %v", err)
	}
}

func TestACCore051CurrentKeySkipsPrevious(t *testing.T) {
	id := uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	store := newMem()
	store.put(id, "shop", "v1:current-ciphertext", crypto.VersionCurrent)
	spy := &spyCipher{plain: "sample-token", hasPrev: true}
	svc := identity.NewService(store, spy)
	token, err := svc.GitCredential(context.Background(), id)
	if err != nil || token == nil || *token != "sample-token" {
		t.Fatalf("token %v err %v", token, err)
	}
	if len(spy.decrypts) != 1 || spy.decrypts[0] != crypto.VersionCurrent {
		t.Fatalf("вызовы decrypt %v", spy.decrypts)
	}
	if spy.encrypts != 0 {
		t.Fatalf("encrypt вызван %d", spy.encrypts)
	}
	ct, ver, ok := store.snapshot(id)
	if !ok || ct != "v1:current-ciphertext" || ver != crypto.VersionCurrent {
		t.Fatalf("строка изменилась %q %d", ct, ver)
	}
}

func TestACCore061RotatesPreviousKey(t *testing.T) {
	id := uuid.MustParse("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	store := newMem()
	store.put(id, "shop", "v1:old-ciphertext", crypto.VersionCurrent)
	spy := &spyCipher{plain: "sample-token", hasPrev: true, failCurrent: true, encryptResult: "v1:new-ciphertext"}
	svc := identity.NewService(store, spy)
	token, err := svc.GitCredential(context.Background(), id)
	if err != nil || token == nil || *token != "sample-token" {
		t.Fatalf("token %v err %v", token, err)
	}
	if len(spy.decrypts) != 2 || spy.decrypts[0] != crypto.VersionCurrent || spy.decrypts[1] != crypto.VersionPrevious {
		t.Fatalf("вызовы decrypt %v", spy.decrypts)
	}
	if spy.encrypts != 1 || spy.lastPlain != "sample-token" || spy.lastTenant != id {
		t.Fatalf("перешифровка plain %q id %s вызовов %d", spy.lastPlain, spy.lastTenant, spy.encrypts)
	}
	ct, ver, ok := store.snapshot(id)
	if !ok || ct != "v1:new-ciphertext" || ver != crypto.VersionCurrent {
		t.Fatalf("после ротации %q %d", ct, ver)
	}
}

func TestVersionZeroRewritesWithCurrentKey(t *testing.T) {
	id := uuid.MustParse("cccccccc-cccc-4ccc-8ccc-cccccccccccc")
	store := newMem()
	store.put(id, "shop", "v1:legacy-ciphertext", crypto.VersionPrevious)
	spy := &spyCipher{plain: "sample-token", hasPrev: true, encryptResult: "v1:from-zero"}
	svc := identity.NewService(store, spy)
	token, err := svc.GitCredential(context.Background(), id)
	if err != nil || token == nil || *token != "sample-token" {
		t.Fatalf("token %v err %v", token, err)
	}
	if len(spy.decrypts) != 1 || spy.decrypts[0] != crypto.VersionPrevious {
		t.Fatalf("вызовы decrypt %v", spy.decrypts)
	}
	ct, ver, ok := store.snapshot(id)
	if !ok || ct != "v1:from-zero" || ver != crypto.VersionCurrent {
		t.Fatalf("версия 0 не переписана %q %d", ct, ver)
	}
}

func TestACCore061DecryptFailureKeepsRow(t *testing.T) {
	id := uuid.MustParse("dddddddd-dddd-4ddd-8ddd-dddddddddddd")
	const stored = "v1:untouched-ciphertext"
	store := newMem()
	store.put(id, "shop", stored, crypto.VersionCurrent)
	spy := &spyCipher{plain: "sample-token", hasPrev: true, failCurrent: true, failPrevious: true}
	svc := identity.NewService(store, spy)
	logs := captureLog(t)
	_, err := svc.GitCredential(context.Background(), id)
	assertCode(t, err, "TOKEN_DECRYPT_FAILED")
	if strings.Contains(err.Error(), "sample-token") || strings.Contains(err.Error(), stored) {
		t.Fatalf("секрет в ошибке %v", err)
	}
	ct, ver, ok := store.snapshot(id)
	if !ok || ct != stored || ver != crypto.VersionCurrent {
		t.Fatalf("строка изменилась %q %d", ct, ver)
	}
	text := logs.String()
	if strings.Contains(text, "sample-token") || strings.Contains(text, stored) {
		t.Fatalf("секрет в логе %s", text)
	}
	if !strings.Contains(text, "TOKEN_DECRYPT_FAILED") || !strings.Contains(text, id.String()) {
		t.Fatalf("лог %s", text)
	}
}

func TestCurrentFailureWithoutPreviousDoesNotCallIt(t *testing.T) {
	id := uuid.MustParse("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee")
	store := newMem()
	store.put(id, "shop", "v1:only-current", crypto.VersionCurrent)
	spy := &spyCipher{failCurrent: true, hasPrev: false}
	svc := identity.NewService(store, spy)
	_, err := svc.GitCredential(context.Background(), id)
	assertCode(t, err, "TOKEN_DECRYPT_FAILED")
	if len(spy.decrypts) != 1 || spy.decrypts[0] != crypto.VersionCurrent {
		t.Fatalf("вызовы decrypt %v", spy.decrypts)
	}
	ct, _, ok := store.snapshot(id)
	if !ok || ct != "v1:only-current" {
		t.Fatalf("строка %q", ct)
	}
}

func TestUnknownKeyVersionDoesNotDecrypt(t *testing.T) {
	id := uuid.MustParse("ffffffff-ffff-4fff-8fff-ffffffffffff")
	store := newMem()
	store.put(id, "shop", "v1:odd-version", 7)
	spy := &spyCipher{plain: "sample-token", hasPrev: true}
	svc := identity.NewService(store, spy)
	_, err := svc.GitCredential(context.Background(), id)
	assertCode(t, err, "TOKEN_DECRYPT_FAILED")
	if len(spy.decrypts) != 0 || spy.encrypts != 0 {
		t.Fatalf("вызовы decrypt %v encrypt %d", spy.decrypts, spy.encrypts)
	}
	ct, ver, ok := store.snapshot(id)
	if !ok || ct != "v1:odd-version" || ver != 7 {
		t.Fatalf("строка %q %d", ct, ver)
	}
}

func TestRewriteFailureKeepsRowAndHidesToken(t *testing.T) {
	id := uuid.MustParse("12121212-1212-4121-8121-121212121212")
	store := newMem()
	store.put(id, "shop", "v1:before-rewrite", crypto.VersionCurrent)
	spy := &spyCipher{plain: "sample-token", hasPrev: true, failCurrent: true, encryptErr: errors.New("nonce sample-token v1:before-rewrite")}
	svc := identity.NewService(store, spy)
	token, err := svc.GitCredential(context.Background(), id)
	if token != nil {
		t.Fatal("токен возвращён без записи")
	}
	assertCode(t, err, "INTERNAL")
	if strings.Contains(err.Error(), "sample-token") || strings.Contains(err.Error(), "v1:before-rewrite") {
		t.Fatalf("секрет в ошибке %v", err)
	}
	ct, ver, ok := store.snapshot(id)
	if !ok || ct != "v1:before-rewrite" || ver != crypto.VersionCurrent {
		t.Fatalf("строка %q %d", ct, ver)
	}
}

func TestGitCredentialUnknownTenant(t *testing.T) {
	svc := identity.NewService(newMem(), &spyCipher{})
	_, err := svc.GitCredential(context.Background(), uuid.New())
	assertCode(t, err, "TENANT_NOT_FOUND")
}

func TestRealRotationRoundTrip(t *testing.T) {
	oldKey := bytes.Repeat([]byte{0x71}, 32)
	newKey := bytes.Repeat([]byte{0x72}, 32)
	oldBox := mustCipher(t, oldKey, nil)
	id := uuid.MustParse("13131313-1313-4131-8131-131313131313")
	ct, ver, err := oldBox.Encrypt(id, "sample-token")
	if err != nil || ver != crypto.VersionCurrent {
		t.Fatal(err)
	}
	store := newMem()
	store.put(id, "shop", ct, crypto.VersionCurrent)
	rotated := mustCipher(t, newKey, oldKey)
	svc := identity.NewService(store, rotated)
	token, err := svc.GitCredential(context.Background(), id)
	if err != nil || token == nil || *token != "sample-token" {
		t.Fatalf("token %v err %v", token, err)
	}
	next, nextVer, ok := store.snapshot(id)
	if !ok || nextVer != crypto.VersionCurrent || next == ct || !strings.HasPrefix(next, "v1:") {
		t.Fatalf("перешифровка %q %d", next, nextVer)
	}
	got, err := rotated.Decrypt(id, next, crypto.VersionCurrent)
	if err != nil || got != "sample-token" {
		t.Fatalf("новый ключ %q %v", got, err)
	}
	again, err := svc.GitCredential(context.Background(), id)
	if err != nil || again == nil || *again != "sample-token" {
		t.Fatalf("повтор %v %v", again, err)
	}
	kept, _, ok := store.snapshot(id)
	if !ok || kept != next {
		t.Fatal("повтор переписал ciphertext")
	}
}

func mustCipher(t *testing.T, current, previous []byte) *crypto.Cipher {
	t.Helper()
	box, err := crypto.New(current, previous)
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func assertCode(t *testing.T, err error, code string) {
	t.Helper()
	var domain *httpx.Error
	if !errors.As(err, &domain) || domain.Code != code {
		t.Fatalf("код %s, ошибка %v", code, err)
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(log.New(&buf, "info"))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}
