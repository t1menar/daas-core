package identity_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/t1menar/daas-core/internal/identity"
	"github.com/t1menar/daas-core/internal/platform/crypto"
	"github.com/t1menar/daas-core/internal/platform/postgres"
)

const testRolePassword = "change-me"

var coreDSN string

func TestMain(m *testing.M) {
	admin := os.Getenv("DAAS_TEST_DATABASE_URL")
	if admin == "" {
		os.Exit(m.Run())
	}
	dsn, cleanup, err := bootCore(admin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	coreDSN = dsn
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func TestDBACCore005ColumnHasPrefix(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	key := bytes.Repeat([]byte{0x81}, 32)
	handler, box := newCoreHandler(t, key, nil)
	rec := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop","deploy_token":"sample-token"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	id := assertTenantBodyCreated(t, rec.Body.Bytes(), true)
	if bytes.Contains(rec.Body.Bytes(), []byte("sample-token")) {
		t.Fatalf("токен в POST %s", rec.Body.Bytes())
	}
	ct, ver, ok := loadSecret(t, id)
	if !ok || ver != crypto.VersionCurrent || !strings.HasPrefix(ct, "v1:") || strings.Contains(ct, "sample-token") {
		t.Fatalf("колонка %q версия %d", ct, ver)
	}
	plain, err := box.Decrypt(id, ct, ver)
	if err != nil || plain != "sample-token" {
		t.Fatalf("расшифровка %q %v", plain, err)
	}
	got := request(handler, http.MethodGet, "/api/v1/tenants/"+id.String(), "")
	if got.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", got.Code, got.Body.Bytes())
	}
	if bytes.Contains(got.Body.Bytes(), []byte("sample-token")) || bytes.Contains(got.Body.Bytes(), []byte(ct)) {
		t.Fatalf("секрет в GET %s", got.Body.Bytes())
	}
	assertTenantBodyCreated(t, got.Body.Bytes(), true)
}

func TestDBACCore051DoesNotRewrite(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	current := bytes.Repeat([]byte{0x82}, 32)
	previous := bytes.Repeat([]byte{0x83}, 32)
	box := mustCipher(t, current, previous)
	recorder := &recordingCipher{Cipher: box}
	handler := mount(identity.NewService(identity.NewRepo(coreDSN), recorder))
	rec := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop","deploy_token":"sample-token"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	id := assertTenantBodyCreated(t, rec.Body.Bytes(), true)
	before, ver, ok := loadSecret(t, id)
	if !ok || ver != crypto.VersionCurrent {
		t.Fatalf("до чтения %q %d", before, ver)
	}
	recorder.decrypts = nil
	cred := request(handler, http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if cred.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", cred.Code, cred.Body.Bytes())
	}
	assertCredential(t, cred.Body.Bytes(), "sample-token")
	if len(recorder.decrypts) != 1 || recorder.decrypts[0] != crypto.VersionCurrent {
		t.Fatalf("вызовы decrypt %v", recorder.decrypts)
	}
	after, ver, ok := loadSecret(t, id)
	if !ok || after != before || ver != crypto.VersionCurrent {
		t.Fatalf("строка изменилась %q %d", after, ver)
	}
}

func TestDBACCore060LogOmitsToken(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	key := bytes.Repeat([]byte{0x84}, 32)
	keyText := base64.StdEncoding.EncodeToString(key)
	handler, _ := newCoreHandler(t, key, bytes.Repeat([]byte{0x85}, 32))
	logs := captureLog(t)
	stdLog := captureStdLog(t)
	rec := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop","deploy_token":"sample-token"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	id := assertTenantBodyCreated(t, rec.Body.Bytes(), true)
	ct, _, ok := loadSecret(t, id)
	if !ok {
		t.Fatal("нет ciphertext")
	}
	cred := request(handler, http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if cred.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", cred.Code, cred.Body.Bytes())
	}
	assertCredential(t, cred.Body.Bytes(), "sample-token")
	text := logs.String() + stdLog.String()
	for _, secret := range []string{"sample-token", ct, keyText, testRolePassword} {
		if strings.Contains(text, secret) {
			t.Fatalf("секрет в логе %s", text)
		}
	}
}

func TestDBACCore061RotationAndFailure(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	oldKey := bytes.Repeat([]byte{0x86}, 32)
	newKey := bytes.Repeat([]byte{0x87}, 32)
	otherKey := bytes.Repeat([]byte{0x88}, 32)
	oldBox := mustCipher(t, oldKey, nil)
	id := uuid.New()
	ct, ver, err := oldBox.Encrypt(id, "sample-token")
	if err != nil || ver != crypto.VersionCurrent {
		t.Fatal(err)
	}
	insertTenant(t, id, "shop", ct, crypto.VersionCurrent)
	recorder := &recordingCipher{Cipher: mustCipher(t, newKey, oldKey)}
	handler := mount(identity.NewService(identity.NewRepo(coreDSN), recorder))
	logs := captureLog(t)
	cred := request(handler, http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if cred.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", cred.Code, cred.Body.Bytes())
	}
	assertCredential(t, cred.Body.Bytes(), "sample-token")
	if len(recorder.decrypts) != 2 || recorder.decrypts[0] != crypto.VersionCurrent || recorder.decrypts[1] != crypto.VersionPrevious {
		t.Fatalf("вызовы decrypt %v", recorder.decrypts)
	}
	next, nextVer, ok := loadSecret(t, id)
	if !ok || next == ct || nextVer != crypto.VersionCurrent || !strings.HasPrefix(next, "v1:") {
		t.Fatalf("после ротации %q %d", next, nextVer)
	}
	plain, err := recorder.Decrypt(id, next, crypto.VersionCurrent)
	if err != nil || plain != "sample-token" {
		t.Fatalf("новый ключ %q %v", plain, err)
	}
	recorder.decrypts = nil
	again := request(handler, http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if again.Code != http.StatusOK {
		t.Fatalf("повтор %d %s", again.Code, again.Body.Bytes())
	}
	if len(recorder.decrypts) != 1 || recorder.decrypts[0] != crypto.VersionCurrent {
		t.Fatalf("повторные вызовы %v", recorder.decrypts)
	}
	kept, _, ok := loadSecret(t, id)
	if !ok || kept != next {
		t.Fatal("повтор переписал ciphertext")
	}

	brokenID := uuid.New()
	brokenBox := mustCipher(t, otherKey, nil)
	broken, _, err := brokenBox.Encrypt(brokenID, "sample-token")
	if err != nil {
		t.Fatal(err)
	}
	insertTenant(t, brokenID, "payments", broken, crypto.VersionCurrent)
	recorder.decrypts = nil
	fail := request(handler, http.MethodGet, "/internal/tenants/"+brokenID.String()+"/git-credential", "")
	if fail.Code != http.StatusInternalServerError {
		t.Fatalf("код %d тело %s", fail.Code, fail.Body.Bytes())
	}
	assertErrorCode(t, fail.Body.Bytes(), "TOKEN_DECRYPT_FAILED", "Токен не расшифрован")
	still, stillVer, ok := loadSecret(t, brokenID)
	if !ok || still != broken || stillVer != crypto.VersionCurrent {
		t.Fatalf("строка изменилась %q %d", still, stillVer)
	}
	text := logs.String()
	for _, secret := range []string{"sample-token", broken, next, ct} {
		if strings.Contains(text, secret) {
			t.Fatalf("секрет в логе %s", text)
		}
	}
}

func TestDBNullTokenAndDeletedTenant(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	handler, _ := newCoreHandler(t, bytes.Repeat([]byte{0x89}, 32), nil)
	rec := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop","deploy_token":"   "}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	id := assertTenantBodyCreated(t, rec.Body.Bytes(), false)
	if _, _, ok := loadSecret(t, id); ok {
		t.Fatal("пустой токен записан")
	}
	cred := request(handler, http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if cred.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", cred.Code, cred.Body.Bytes())
	}
	assertCredentialNull(t, cred.Body.Bytes())
	execSQL(t, `UPDATE tenant SET deleted_at = now() WHERE id = $1::uuid`, id.String())
	missing := request(handler, http.MethodGet, "/api/v1/tenants/"+id.String(), "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("код %d тело %s", missing.Code, missing.Body.Bytes())
	}
	assertErrorCode(t, missing.Body.Bytes(), "TENANT_NOT_FOUND", "Тенант не найден")
	hidden := request(handler, http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if hidden.Code != http.StatusNotFound {
		t.Fatalf("код %d тело %s", hidden.Code, hidden.Body.Bytes())
	}
}

func TestDBDuplicateNameAndRollback(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	handler, box := newCoreHandler(t, bytes.Repeat([]byte{0x8a}, 32), nil)
	first := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop","deploy_token":"sample-token"}`)
	if first.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", first.Code, first.Body.Bytes())
	}
	id := assertTenantBodyCreated(t, first.Body.Bytes(), true)
	second := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop","deploy_token":"other-token"}`)
	if second.Code != http.StatusConflict {
		t.Fatalf("код %d тело %s", second.Code, second.Body.Bytes())
	}
	assertErrorCode(t, second.Body.Bytes(), "CONFLICT", "Имя уже занято")
	if bytes.Contains(second.Body.Bytes(), []byte("other-token")) || bytes.Contains(second.Body.Bytes(), []byte("sample-token")) {
		t.Fatalf("токен в конфликте %s", second.Body.Bytes())
	}
	before, ver, ok := loadSecret(t, id)
	if !ok || ver != crypto.VersionCurrent {
		t.Fatal("нет исходного ciphertext")
	}
	repo := identity.NewRepo(coreDSN)
	err := repo.WithToken(context.Background(), id, func(row *identity.TokenRow) error {
		next := "v1:should-not-stick"
		version := crypto.VersionCurrent
		row.Ciphertext = &next
		row.KeyVersion = &version
		row.Changed = true
		return errors.New("сбой")
	})
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	after, afterVer, ok := loadSecret(t, id)
	if !ok || after != before || afterVer != ver {
		t.Fatalf("rollback не сдержал %q %d", after, afterVer)
	}
	plain, err := box.Decrypt(id, after, afterVer)
	if err != nil || plain != "sample-token" {
		t.Fatalf("после rollback %q %v", plain, err)
	}
}

func TestDBVersionZeroRewrites(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	oldKey := bytes.Repeat([]byte{0x8b}, 32)
	newKey := bytes.Repeat([]byte{0x8c}, 32)
	oldBox := mustCipher(t, oldKey, nil)
	id := uuid.New()
	ct, _, err := oldBox.Encrypt(id, "sample-token")
	if err != nil {
		t.Fatal(err)
	}
	insertTenant(t, id, "legacy", ct, crypto.VersionPrevious)
	handler, box := newCoreHandler(t, newKey, oldKey)
	rec := request(handler, http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertCredential(t, rec.Body.Bytes(), "sample-token")
	next, ver, ok := loadSecret(t, id)
	if !ok || ver != crypto.VersionCurrent || next == ct || !strings.HasPrefix(next, "v1:") {
		t.Fatalf("версия 0 %q %d", next, ver)
	}
	plain, err := box.Decrypt(id, next, crypto.VersionCurrent)
	if err != nil || plain != "sample-token" {
		t.Fatalf("текущий ключ %q %v", plain, err)
	}
}

type recordingCipher struct {
	identity.Cipher
	decrypts []int
}

func (c *recordingCipher) Decrypt(id uuid.UUID, ciphertext string, version int) (string, error) {
	c.decrypts = append(c.decrypts, version)
	return c.Cipher.Decrypt(id, ciphertext, version)
}

func newCoreHandler(t *testing.T, current, previous []byte) (http.Handler, *crypto.Cipher) {
	t.Helper()
	requireCore(t)
	box := mustCipher(t, current, previous)
	return mount(identity.NewService(identity.NewRepo(coreDSN), box)), box
}

func requireCore(t *testing.T) {
	t.Helper()
	if os.Getenv("DAAS_TEST_DATABASE_URL") == "" {
		t.Fatal("DAAS_TEST_DATABASE_URL не задан: нужен PostgreSQL 16")
	}
	if coreDSN == "" {
		t.Fatal("база для тестов не поднята")
	}
}

func resetTenants(t *testing.T) {
	t.Helper()
	execSQL(t, `DELETE FROM outbox`)
	execSQL(t, `DELETE FROM service`)
	execSQL(t, `DELETE FROM tenant`)
}

func insertTenant(t *testing.T, id uuid.UUID, name, ciphertext string, version int) {
	t.Helper()
	execSQL(t, `
		INSERT INTO tenant (id, org_id, name, deploy_token_ciphertext, deploy_token_key_version)
		VALUES ($1::uuid, '00000000-0000-4000-8000-000000000001', $2, $3, $4)
	`, id.String(), name, ciphertext, version)
}

func loadSecret(t *testing.T, id uuid.UUID) (string, int, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := connectCore(ctx, t)
	defer func() { _ = conn.Close(ctx) }()
	var ciphertext *string
	var version *int32
	if err := conn.QueryRow(ctx, `
		SELECT deploy_token_ciphertext, deploy_token_key_version
		FROM tenant WHERE id = $1::uuid
	`, id.String()).Scan(&ciphertext, &version); err != nil {
		t.Fatal(redactTest(err))
	}
	if ciphertext == nil || version == nil {
		return "", 0, false
	}
	return *ciphertext, int(*version), true
}

func execSQL(t *testing.T, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := connectCore(ctx, t)
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, query, args...); err != nil {
		t.Fatal(redactTest(err))
	}
}

func connectCore(ctx context.Context, t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, coreDSN)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	return conn
}

func assertTenantBodyCreated(t *testing.T, raw []byte, tokenSet bool) uuid.UUID {
	t.Helper()
	var body struct {
		ID             string `json:"id"`
		Name           string `json:"name"`
		DeployTokenSet bool   `json:"deploy_token_set"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		t.Fatal(err)
	}
	id, err := uuid.Parse(body.ID)
	if err != nil || body.Name != "shop" && body.Name != "payments" && body.Name != "legacy" || body.DeployTokenSet != tokenSet {
		t.Fatalf("тело %s", raw)
	}
	if body.Name == "shop" || body.Name == "payments" || body.Name == "legacy" {
		return id
	}
	t.Fatalf("тело %s", raw)
	return uuid.UUID{}
}

func bootCore(adminDSN string) (string, func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	defer func() { _ = admin.Close(ctx) }()
	var serverVersion string
	if err := admin.QueryRow(ctx, "SHOW server_version").Scan(&serverVersion); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	if !strings.HasPrefix(serverVersion, "16.") {
		return "", nil, fmt.Errorf("нужен PostgreSQL 16, сейчас %s", serverVersion)
	}
	if err := ensureRole(ctx, admin, "daas_core", true); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	if err := ensureRole(ctx, admin, "daas_analyzer", false); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	if err := ensureRole(ctx, admin, "daas_migrator", true); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	dbName := fmt.Sprintf("daas_tok_%d", time.Now().UnixNano())
	ident := pgx.Identifier{dbName}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident+" OWNER daas_migrator"); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	cleanup := func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer dropCancel()
		dropAdmin, err := pgx.Connect(dropCtx, adminDSN)
		if err != nil {
			return
		}
		defer func() { _ = dropAdmin.Close(dropCtx) }()
		_, _ = dropAdmin.Exec(dropCtx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)
		_, _ = dropAdmin.Exec(dropCtx, "DROP DATABASE IF EXISTS "+ident)
	}
	migDSN := roleDSN(adminDSN, "daas_migrator", dbName)
	if _, err := postgres.Migrate(ctx, migDSN); err != nil {
		cleanup()
		return "", nil, err
	}
	return roleDSN(adminDSN, "daas_core", dbName), cleanup, nil
}

func ensureRole(ctx context.Context, admin *pgx.Conn, name string, login bool) error {
	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, name).Scan(&exists); err != nil {
		return err
	}
	ident := pgx.Identifier{name}.Sanitize()
	var query string
	switch {
	case exists && login:
		query = fmt.Sprintf("ALTER ROLE %s LOGIN PASSWORD '%s'", ident, testRolePassword)
	case exists:
		return nil
	case login:
		query = fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", ident, testRolePassword)
	default:
		query = "CREATE ROLE " + ident
	}
	return execRole(ctx, admin, query, login, ident)
}

func execRole(ctx context.Context, admin *pgx.Conn, query string, login bool, ident string) error {
	alter := fmt.Sprintf("ALTER ROLE %s LOGIN PASSWORD '%s'", ident, testRolePassword)
	var err error
	for attempt := 0; attempt < 8; attempt++ {
		_, err = admin.Exec(ctx, query)
		if err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42710" {
			if !login {
				return nil
			}
			_, err = admin.Exec(ctx, alter)
			if err == nil {
				return nil
			}
		}
		if errors.As(err, &pgErr) && (pgErr.Code == "XX000" || pgErr.Code == "40001" || pgErr.Code == "40P01") {
			time.Sleep(time.Duration(25*(attempt+1)) * time.Millisecond)
			continue
		}
		return err
	}
	return err
}

func roleDSN(adminDSN, role, dbName string) string {
	parsed, err := url.Parse(adminDSN)
	if err != nil {
		return ""
	}
	parsed.User = url.UserPassword(role, testRolePassword)
	parsed.Path = "/" + dbName
	q := parsed.Query()
	if q.Get("sslmode") == "" {
		q.Set("sslmode", "disable")
	}
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

func redactTest(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	msg = strings.ReplaceAll(msg, coreDSN, "redacted-dsn")
	msg = strings.ReplaceAll(msg, testRolePassword, "redacted")
	return msg
}

func redactDSN(dsn string, err error) error {
	msg := err.Error()
	parsed, parseErr := url.Parse(dsn)
	if parseErr == nil && parsed.User != nil {
		if password, ok := parsed.User.Password(); ok && password != "" {
			msg = strings.ReplaceAll(msg, password, "redacted")
		}
	}
	msg = strings.ReplaceAll(msg, testRolePassword, "redacted")
	return errors.New(msg)
}
