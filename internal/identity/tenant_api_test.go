package identity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/identity"
	"github.com/t1menar/daas-core/internal/platform/crypto"
)

var traceRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func TestACCore001CreateAndConflict(t *testing.T) {
	handler, store := mountTenant(t)
	rec := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	id := assertTenantJSON(t, rec.Body.Bytes(), "shop", false)
	assertTraceUUID(t, rec)
	if _, _, ok := store.snapshot(id); ok {
		t.Fatal("пустой токен записан")
	}
	spaced := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"  shop  "}`)
	if spaced.Code != http.StatusConflict {
		t.Fatalf("код %d тело %s", spaced.Code, spaced.Body.Bytes())
	}
	assertErrorCode(t, spaced.Body.Bytes(), "CONFLICT", "Имя уже занято")
	again := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop"}`)
	if again.Code != http.StatusConflict {
		t.Fatalf("код %d тело %s", again.Code, again.Body.Bytes())
	}
	assertErrorCode(t, again.Body.Bytes(), "CONFLICT", "Имя уже занято")
	if bytes.Contains(again.Body.Bytes(), []byte("sample-token")) {
		t.Fatalf("секрет в конфликте %s", again.Body.Bytes())
	}
	blank := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"   "}`)
	if blank.Code != http.StatusBadRequest {
		t.Fatalf("код %d тело %s", blank.Code, blank.Body.Bytes())
	}
	assertField(t, blank.Body.Bytes(), "name")
}

func TestACCore002ListHidesCiphertext(t *testing.T) {
	handler, store := mountTenant(t)
	shop := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop"}`)
	if shop.Code != http.StatusCreated {
		t.Fatalf("shop %d %s", shop.Code, shop.Body.Bytes())
	}
	payments := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"payments","deploy_token":" sample-token "}`)
	if payments.Code != http.StatusCreated {
		t.Fatalf("payments %d %s", payments.Code, payments.Body.Bytes())
	}
	payID := assertTenantJSON(t, payments.Body.Bytes(), "payments", true)
	ct, _, ok := store.snapshot(payID)
	if !ok || !strings.HasPrefix(ct, "v1:") || strings.Contains(ct, "sample-token") {
		t.Fatalf("ciphertext %q", ct)
	}
	list := request(handler, http.MethodGet, "/api/v1/tenants?limit=1&cursor=shop", "")
	if list.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", list.Code, list.Body.Bytes())
	}
	assertTraceUUID(t, list)
	items := decodeTenantList(t, list.Body.Bytes())
	if len(items) != 2 || items[0].Name != "payments" || items[1].Name != "shop" {
		t.Fatalf("порядок %+v", items)
	}
	if items[0].ID != payID.String() || items[0].DeployTokenSet != true || items[1].DeployTokenSet != false {
		t.Fatalf("поля %+v", items)
	}
	raw := list.Body.Bytes()
	for _, secret := range []string{ct, "sample-token", "ciphertext", `"deploy_token"`} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("секрет %q в списке %s", secret, raw)
		}
	}
}

func TestACCore041ClearTokenAndDelete(t *testing.T) {
	handler, store := mountTenant(t)
	created := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop","deploy_token":" sample-token "}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", created.Code, created.Body.Bytes())
	}
	id := assertTenantJSON(t, created.Body.Bytes(), "shop", true)
	if _, _, ok := store.snapshot(id); !ok {
		t.Fatal("токен не записан")
	}
	cleared := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+id.String(), `{"clear_deploy_token":true}`)
	if cleared.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", cleared.Code, cleared.Body.Bytes())
	}
	assertTenantBody(t, cleared.Body.Bytes(), id.String(), "shop", false)
	if bytes.Contains(cleared.Body.Bytes(), []byte("sample-token")) {
		t.Fatalf("токен в PATCH %s", cleared.Body.Bytes())
	}
	if _, _, ok := store.snapshot(id); ok {
		t.Fatal("ciphertext остался")
	}
	cred := request(handler, http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if cred.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", cred.Code, cred.Body.Bytes())
	}
	assertCredentialNull(t, cred.Body.Bytes())
	removed := request(handler, http.MethodDelete, "/api/v1/ops/tenants/"+id.String(), "")
	if removed.Code != http.StatusNoContent || removed.Body.Len() != 0 {
		t.Fatalf("код %d тело %s", removed.Code, removed.Body.Bytes())
	}
	assertTraceUUID(t, removed)
	missing := request(handler, http.MethodGet, "/api/v1/tenants/"+id.String(), "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("код %d тело %s", missing.Code, missing.Body.Bytes())
	}
	assertErrorCode(t, missing.Body.Bytes(), "TENANT_NOT_FOUND", "Тенант не найден")
	repeat := request(handler, http.MethodDelete, "/api/v1/ops/tenants/"+id.String(), "")
	if repeat.Code != http.StatusNotFound {
		t.Fatalf("повтор %d %s", repeat.Code, repeat.Body.Bytes())
	}
	assertErrorCode(t, repeat.Body.Bytes(), "TENANT_NOT_FOUND", "Тенант не найден")
	list := request(handler, http.MethodGet, "/api/v1/tenants", "")
	items := decodeTenantList(t, list.Body.Bytes())
	if len(items) != 0 {
		t.Fatalf("удалённый в списке %+v", items)
	}
}

func TestACCore045TraceID(t *testing.T) {
	handler, _ := mountTenant(t)
	created := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", created.Code, created.Body.Bytes())
	}
	okTrace := assertTraceUUID(t, created)
	missing := request(handler, http.MethodGet, "/api/v1/tenants/"+uuid.NewString(), "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("код %d тело %s", missing.Code, missing.Body.Bytes())
	}
	missTrace := assertTraceUUID(t, missing)
	if okTrace == missTrace {
		t.Fatal("один trace на два ответа")
	}
	health := request(handler, http.MethodGet, "/healthz", "")
	if health.Code != http.StatusOK {
		t.Fatalf("health %d", health.Code)
	}
	assertTraceUUID(t, health)
	unknown := request(handler, http.MethodGet, "/api/v1/missing", "")
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("код %d", unknown.Code)
	}
	assertTraceUUID(t, unknown)
	bad := request(handler, http.MethodGet, "/api/v1/tenants/not-a-uuid", "")
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("код %d тело %s", bad.Code, bad.Body.Bytes())
	}
	assertField(t, bad.Body.Bytes(), "tenantId")
	assertTraceUUID(t, bad)
}

func TestPatchEmptyBodyKeepsTenant(t *testing.T) {
	handler, store := mountTenant(t)
	created := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop","deploy_token":"sample-token"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", created.Code, created.Body.Bytes())
	}
	id := assertTenantJSON(t, created.Body.Bytes(), "shop", true)
	kept := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+id.String(), "")
	if kept.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", kept.Code, kept.Body.Bytes())
	}
	assertTenantBody(t, kept.Body.Bytes(), id.String(), "shop", true)
	if _, _, ok := store.snapshot(id); !ok {
		t.Fatal("пустое тело стёрло токен")
	}
}

func TestPatchWritesTokenAndRejectsConflict(t *testing.T) {
	handler, store := mountTenant(t)
	created := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop"}`)
	shopID := assertTenantJSON(t, created.Body.Bytes(), "shop", false)
	other := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"payments"}`)
	payID := assertTenantJSON(t, other.Body.Bytes(), "payments", false)
	renamed := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+payID.String(), `{"name":"  billing  "}`)
	if renamed.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", renamed.Code, renamed.Body.Bytes())
	}
	assertTenantBody(t, renamed.Body.Bytes(), payID.String(), "billing", false)
	clash := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+payID.String(), `{"name":" shop "}`)
	if clash.Code != http.StatusConflict {
		t.Fatalf("код %d тело %s", clash.Code, clash.Body.Bytes())
	}
	assertErrorCode(t, clash.Body.Bytes(), "CONFLICT", "Имя уже занято")
	both := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+shopID.String(), `{"deploy_token":"next-token","clear_deploy_token":true}`)
	if both.Code != http.StatusBadRequest {
		t.Fatalf("код %d тело %s", both.Code, both.Body.Bytes())
	}
	assertErrorCode(t, both.Body.Bytes(), "VALIDATION_ERROR", "Нельзя одновременно записать и стереть токен")
	logs := captureLog(t)
	set := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+shopID.String(), `{"deploy_token":" next-token "}`)
	if set.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", set.Code, set.Body.Bytes())
	}
	assertTenantBody(t, set.Body.Bytes(), shopID.String(), "shop", true)
	if bytes.Contains(set.Body.Bytes(), []byte("next-token")) || strings.Contains(logs.String(), "next-token") {
		t.Fatalf("токен в ответе или логе %s %s", set.Body.Bytes(), logs.String())
	}
	ct, ver, ok := store.snapshot(shopID)
	if !ok || ver != crypto.VersionCurrent || strings.Contains(ct, "next-token") {
		t.Fatalf("колонка %q %d", ct, ver)
	}
	cred := request(handler, http.MethodGet, "/internal/tenants/"+shopID.String()+"/git-credential", "")
	assertCredential(t, cred.Body.Bytes(), "next-token")
	blank := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+shopID.String(), `{"deploy_token":"   "}`)
	if blank.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", blank.Code, blank.Body.Bytes())
	}
	assertTenantBody(t, blank.Body.Bytes(), shopID.String(), "shop", true)
	kept, _, ok := store.snapshot(shopID)
	if !ok || kept != ct {
		t.Fatal("пустой токен стёр ciphertext")
	}
	missing := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+uuid.NewString(), `{"name":"other"}`)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("код %d тело %s", missing.Code, missing.Body.Bytes())
	}
	assertErrorCode(t, missing.Body.Bytes(), "TENANT_NOT_FOUND", "Тенант не найден")
	gone := request(handler, http.MethodDelete, "/api/v1/ops/tenants/"+uuid.NewString(), "")
	if gone.Code != http.StatusNotFound {
		t.Fatalf("код %d тело %s", gone.Code, gone.Body.Bytes())
	}
}

func TestPatchAndListServiceRules(t *testing.T) {
	store := newMem()
	svc := identity.NewService(store, mustCipher(t, bytes.Repeat([]byte{0x72}, 32), nil))
	ctx := context.Background()
	shop, err := svc.CreateTenant(ctx, " shop ", "")
	if err != nil {
		t.Fatal(err)
	}
	payments, err := svc.CreateTenant(ctx, "payments", " sample-token ")
	if err != nil || !payments.DeployTokenSet {
		t.Fatalf("payments %+v %v", payments, err)
	}
	items, err := svc.ListTenants(ctx)
	if err != nil || len(items) != 2 || items[0].Name != "payments" || items[1].Name != "shop" {
		t.Fatalf("список %+v %v", items, err)
	}
	cleared, err := svc.PatchTenant(ctx, payments.ID, identity.TenantPatch{ClearToken: true})
	if err != nil || cleared.DeployTokenSet || cleared.Name != "payments" {
		t.Fatalf("снятие %+v %v", cleared, err)
	}
	if _, _, ok := store.snapshot(payments.ID); ok {
		t.Fatal("ciphertext остался")
	}
	renamed, err := svc.PatchTenant(ctx, payments.ID, identity.TenantPatch{Name: strPtr("  billing ")})
	if err != nil || renamed.Name != "billing" {
		t.Fatalf("имя %+v %v", renamed, err)
	}
	_, err = svc.PatchTenant(ctx, payments.ID, identity.TenantPatch{Name: strPtr("shop")})
	assertCode(t, err, "CONFLICT")
	_, err = svc.PatchTenant(ctx, payments.ID, identity.TenantPatch{Name: strPtr("  ")})
	assertCode(t, err, "VALIDATION_ERROR")
	_, err = svc.PatchTenant(ctx, payments.ID, identity.TenantPatch{Name: strPtr(strings.Repeat("я", 121))})
	assertCode(t, err, "VALIDATION_ERROR")
	token := "next-token"
	_, err = svc.PatchTenant(ctx, shop.ID, identity.TenantPatch{DeployToken: &token, ClearToken: true})
	assertCode(t, err, "VALIDATION_ERROR")
	if _, _, ok := store.snapshot(shop.ID); ok {
		t.Fatal("противоречивый PATCH записал токен")
	}
	_, err = svc.PatchTenant(ctx, uuid.New(), identity.TenantPatch{ClearToken: true})
	assertCode(t, err, "TENANT_NOT_FOUND")
	if err := svc.DeleteTenant(ctx, shop.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetTenant(ctx, shop.ID); err == nil {
		t.Fatal("удалённый читается")
	}
	assertCode(t, errFromGet(svc, shop.ID), "TENANT_NOT_FOUND")
	left, err := svc.ListTenants(ctx)
	if err != nil || len(left) != 1 || left[0].ID != payments.ID {
		t.Fatalf("после удаления %+v %v", left, err)
	}
	if err := svc.DeleteTenant(ctx, shop.ID); err == nil {
		t.Fatal("повторный DELETE прошёл")
	}
	assertCode(t, svc.DeleteTenant(ctx, shop.ID), "TENANT_NOT_FOUND")
	store.fail = errBoom
	_, err = svc.ListTenants(ctx)
	assertCode(t, err, "INTERNAL")
	if strings.Contains(err.Error(), "sample-token") || strings.Contains(err.Error(), "postgres://") {
		t.Fatalf("секрет в ошибке %v", err)
	}
}

func errFromGet(svc *identity.Service, id uuid.UUID) error {
	_, err := svc.GetTenant(context.Background(), id)
	return err
}

func mountTenant(t *testing.T) (http.Handler, *memStore) {
	t.Helper()
	store := newMem()
	svc := identity.NewService(store, mustCipher(t, bytes.Repeat([]byte{0x71}, 32), nil))
	return mount(svc), store
}

func assertTenantJSON(t *testing.T, raw []byte, name string, tokenSet bool) uuid.UUID {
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
	if err != nil || body.Name != name || body.DeployTokenSet != tokenSet {
		t.Fatalf("тело %s", raw)
	}
	return id
}

func decodeTenantList(t *testing.T, raw []byte) []struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	DeployTokenSet bool   `json:"deploy_token_set"`
} {
	t.Helper()
	var body struct {
		Items []struct {
			ID             string `json:"id"`
			Name           string `json:"name"`
			DeployTokenSet bool   `json:"deploy_token_set"`
		} `json:"items"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Items == nil {
		t.Fatalf("items null %s", raw)
	}
	return body.Items
}

func assertTraceUUID(t *testing.T, rec interface{ Header() http.Header }) string {
	t.Helper()
	id := rec.Header().Get("X-Trace-Id")
	if !traceRE.MatchString(id) {
		t.Fatalf("X-Trace-Id %q", id)
	}
	return id
}

func assertField(t *testing.T, raw []byte, field string) {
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
	if body.Error.Code != "VALIDATION_ERROR" || body.Error.Details["field"] != field {
		t.Fatalf("тело %s", raw)
	}
	if field == "name" && !strings.Contains(body.Error.Message, "name") {
		t.Fatalf("текст %s", raw)
	}
}

func strPtr(value string) *string { return &value }

var errBoom = boomError{}

type boomError struct{}

func (boomError) Error() string { return "postgres://daas:secret@db/daas sample-token" }
