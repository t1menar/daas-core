package identity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	stdlog "log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/identity"
	"github.com/t1menar/daas-core/internal/platform/crypto"
	"github.com/t1menar/daas-core/internal/platform/httpx"
)

func TestACCore005PublicResponsesHideToken(t *testing.T) {
	id := uuid.MustParse("14141414-1414-4141-8141-141414141414")
	const secret = "sample-token"
	const ciphertext = "v1:hidden-ciphertext-value"
	fake := &fakeUse{
		create: func(name, token string) (identity.Tenant, error) {
			if name != "shop" || token != secret {
				t.Fatalf("create name %q token %q", name, token)
			}
			return identity.Tenant{ID: id, Name: name, DeployTokenSet: true}, nil
		},
		get: func(got uuid.UUID) (identity.Tenant, error) {
			if got != id {
				t.Fatalf("id %s", got)
			}
			return identity.Tenant{ID: id, Name: "shop", DeployTokenSet: true}, nil
		},
	}
	handler := mount(fake)
	rec := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop","deploy_token":"sample-token"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertTenantBody(t, rec.Body.Bytes(), id.String(), "shop", true)
	if bytes.Contains(rec.Body.Bytes(), []byte(secret)) || bytes.Contains(rec.Body.Bytes(), []byte(ciphertext)) {
		t.Fatalf("секрет в ответе %s", rec.Body.Bytes())
	}
	got := request(handler, http.MethodGet, "/api/v1/tenants/"+id.String(), "")
	if got.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", got.Code, got.Body.Bytes())
	}
	assertTenantBody(t, got.Body.Bytes(), id.String(), "shop", true)
	if bytes.Contains(got.Body.Bytes(), []byte(secret)) || bytes.Contains(got.Body.Bytes(), []byte(ciphertext)) {
		t.Fatalf("секрет в GET %s", got.Body.Bytes())
	}
}

func TestACCore060CredentialIsNotLogged(t *testing.T) {
	id := uuid.MustParse("15151515-1515-4151-8151-151515151515")
	secret := "sample-token"
	logs := captureLog(t)
	stdLog := captureStdLog(t)
	fake := &fakeUse{
		cred: func(got uuid.UUID) (*string, error) {
			if got != id {
				t.Fatalf("id %s", got)
			}
			return &secret, nil
		},
	}
	rec := request(mount(fake), http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertCredential(t, rec.Body.Bytes(), secret)
	if rec.Header().Get("X-Trace-Id") == "" {
		t.Fatal("нет trace")
	}
	text := logs.String() + stdLog.String()
	if strings.Contains(text, secret) {
		t.Fatalf("токен в логе %s", text)
	}
}

func TestACCore061HTTPDecryptFailure(t *testing.T) {
	id := uuid.MustParse("16161616-1616-4161-8161-161616161616")
	const secret = "sample-token"
	const ciphertext = "v1:failed-ciphertext"
	logs := captureLog(t)
	fake := &fakeUse{
		cred: func(uuid.UUID) (*string, error) {
			return nil, httpx.NewError("TOKEN_DECRYPT_FAILED", "Токен не расшифрован", map[string]any{"token": secret, "ciphertext": ciphertext})
		},
	}
	rec := request(mount(fake), http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertErrorCode(t, rec.Body.Bytes(), "TOKEN_DECRYPT_FAILED", "Токен не расшифрован")
	if bytes.Contains(rec.Body.Bytes(), []byte(secret)) || bytes.Contains(rec.Body.Bytes(), []byte(ciphertext)) {
		t.Fatalf("секрет в ответе %s", rec.Body.Bytes())
	}
	if strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), ciphertext) {
		t.Fatalf("секрет в логе %s", logs.String())
	}
}

func TestGitCredentialNullAndNotFound(t *testing.T) {
	id := uuid.MustParse("17171717-1717-4171-8171-171717171717")
	fake := &fakeUse{
		cred: func(uuid.UUID) (*string, error) { return nil, nil },
		get: func(uuid.UUID) (identity.Tenant, error) {
			return identity.Tenant{}, httpx.NewError("TENANT_NOT_FOUND", "Тенант не найден", nil)
		},
	}
	rec := request(mount(fake), http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertCredentialNull(t, rec.Body.Bytes())
	missing := request(mount(fake), http.MethodGet, "/api/v1/tenants/"+id.String(), "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("код %d тело %s", missing.Code, missing.Body.Bytes())
	}
	assertErrorCode(t, missing.Body.Bytes(), "TENANT_NOT_FOUND", "Тенант не найден")
}

func TestGitCredentialRejectsBadUUID(t *testing.T) {
	called := false
	fake := &fakeUse{cred: func(uuid.UUID) (*string, error) {
		called = true
		return nil, nil
	}}
	rec := request(mount(fake), http.MethodGet, "/internal/tenants/not-a-uuid/git-credential", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	if called {
		t.Fatal("use case вызван")
	}
	var body struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "VALIDATION_ERROR" || body.Error.Details["field"] != "tenantId" {
		t.Fatalf("тело %s", rec.Body.Bytes())
	}
}

func TestHTTPRotationFailureDoesNotLogToken(t *testing.T) {
	id := uuid.MustParse("18181818-1818-4181-8181-181818181818")
	const secret = "sample-token"
	const stored = "v1:db-ciphertext-sentinel"
	store := newMem()
	store.put(id, "shop", stored, crypto.VersionCurrent)
	spy := &spyCipher{plain: secret, hasPrev: true, failCurrent: true, failPrevious: true}
	logs := captureLog(t)
	rec := request(mount(identity.NewService(store, spy)), http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertErrorCode(t, rec.Body.Bytes(), "TOKEN_DECRYPT_FAILED", "Токен не расшифрован")
	text := logs.String()
	if strings.Contains(text, secret) || strings.Contains(text, stored) {
		t.Fatalf("секрет в логе %s", text)
	}
	if !strings.Contains(text, rec.Header().Get("X-Trace-Id")) {
		t.Fatalf("нет trace в логе %s", text)
	}
	ct, ver, ok := store.snapshot(id)
	if !ok || ct != stored || ver != crypto.VersionCurrent {
		t.Fatalf("строка %q %d", ct, ver)
	}
}

type fakeUse struct {
	create func(name, token string) (identity.Tenant, error)
	list   func() ([]identity.Tenant, error)
	get    func(id uuid.UUID) (identity.Tenant, error)
	patch  func(id uuid.UUID, patch identity.TenantPatch) (identity.Tenant, error)
	remove func(id uuid.UUID) error
	cred   func(id uuid.UUID) (*string, error)
}

func (f *fakeUse) CreateTenant(_ context.Context, name, token string) (identity.Tenant, error) {
	return f.create(name, token)
}

func (f *fakeUse) ListTenants(context.Context) ([]identity.Tenant, error) {
	if f.list == nil {
		return []identity.Tenant{}, nil
	}
	return f.list()
}

func (f *fakeUse) GetTenant(_ context.Context, id uuid.UUID) (identity.Tenant, error) {
	return f.get(id)
}

func (f *fakeUse) PatchTenant(_ context.Context, id uuid.UUID, patch identity.TenantPatch) (identity.Tenant, error) {
	if f.patch == nil {
		return identity.Tenant{}, identity.ErrNotFound
	}
	return f.patch(id, patch)
}

func (f *fakeUse) DeleteTenant(_ context.Context, id uuid.UUID) error {
	if f.remove == nil {
		return identity.ErrNotFound
	}
	return f.remove(id)
}

func (f *fakeUse) GitCredential(_ context.Context, id uuid.UUID) (*string, error) {
	return f.cred(id)
}

func mount(svc identity.UseCase) http.Handler {
	return httpx.New(httpx.Deps{
		Mount: func(mux *http.ServeMux) {
			identity.Mount(mux, svc)
		},
	})
}

func request(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertTenantBody(t *testing.T, raw []byte, id, name string, tokenSet bool) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 3 || body["id"] != id || body["name"] != name || body["deploy_token_set"] != tokenSet {
		t.Fatalf("тело %s", raw)
	}
}

func assertCredential(t *testing.T, raw []byte, token string) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 1 || body["token"] != token {
		t.Fatalf("тело %s", raw)
	}
}

func assertCredentialNull(t *testing.T, raw []byte) {
	t.Helper()
	var body struct {
		Token *string `json:"token"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Token != nil {
		t.Fatalf("token %q", *body.Token)
	}
}

func assertErrorCode(t *testing.T, raw []byte, code, message string) {
	t.Helper()
	var body struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != code || body.Error.Message != message || len(body.Error.Details) != 0 {
		t.Fatalf("тело %s", raw)
	}
}

func captureStdLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := stdlog.Writer()
	stdlog.SetOutput(&buf)
	t.Cleanup(func() { stdlog.SetOutput(prev) })
	return &buf
}
