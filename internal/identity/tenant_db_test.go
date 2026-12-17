package identity_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/t1menar/daas-core/internal/platform/crypto"
)

func TestDBACCore001CreateAndConflict(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	handler, _ := newCoreHandler(t, bytes.Repeat([]byte{0x91}, 32), nil)
	rec := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	id := assertTenantJSON(t, rec.Body.Bytes(), "shop", false)
	assertTraceUUID(t, rec)
	if _, _, ok := loadSecret(t, id); ok {
		t.Fatal("пустой токен записан")
	}
	again := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop"}`)
	if again.Code != http.StatusConflict {
		t.Fatalf("код %d тело %s", again.Code, again.Body.Bytes())
	}
	assertErrorCode(t, again.Body.Bytes(), "CONFLICT", "Имя уже занято")
	spaced := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"  shop  "}`)
	if spaced.Code != http.StatusConflict {
		t.Fatalf("код %d тело %s", spaced.Code, spaced.Body.Bytes())
	}
	assertErrorCode(t, spaced.Body.Bytes(), "CONFLICT", "Имя уже занято")
}

func TestDBACCore002ListHidesCiphertext(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	handler, _ := newCoreHandler(t, bytes.Repeat([]byte{0x92}, 32), nil)
	shop := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop"}`)
	if shop.Code != http.StatusCreated {
		t.Fatalf("shop %d %s", shop.Code, shop.Body.Bytes())
	}
	payments := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"payments","deploy_token":"sample-token"}`)
	if payments.Code != http.StatusCreated {
		t.Fatalf("payments %d %s", payments.Code, payments.Body.Bytes())
	}
	payID := assertTenantJSON(t, payments.Body.Bytes(), "payments", true)
	ct, ver, ok := loadSecret(t, payID)
	if !ok || ver != crypto.VersionCurrent || !strings.HasPrefix(ct, "v1:") {
		t.Fatalf("колонка %q %d", ct, ver)
	}
	list := request(handler, http.MethodGet, "/api/v1/tenants?limit=1", "")
	if list.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", list.Code, list.Body.Bytes())
	}
	items := decodeTenantList(t, list.Body.Bytes())
	if len(items) != 2 || items[0].Name != "payments" || items[1].Name != "shop" {
		t.Fatalf("порядок %+v", items)
	}
	if !items[0].DeployTokenSet || items[1].DeployTokenSet {
		t.Fatalf("флаги %+v", items)
	}
	raw := list.Body.Bytes()
	for _, secret := range []string{ct, "sample-token", "ciphertext", `"deploy_token"`} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("секрет %q в списке %s", secret, raw)
		}
	}
}

func TestDBACCore041ClearTokenAndDelete(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	handler, _ := newCoreHandler(t, bytes.Repeat([]byte{0x93}, 32), nil)
	created := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop","deploy_token":"sample-token"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("код %d тело %s", created.Code, created.Body.Bytes())
	}
	id := assertTenantJSON(t, created.Body.Bytes(), "shop", true)
	cleared := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+id.String(), `{"clear_deploy_token":true}`)
	if cleared.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", cleared.Code, cleared.Body.Bytes())
	}
	assertTenantBody(t, cleared.Body.Bytes(), id.String(), "shop", false)
	if _, _, ok := loadSecret(t, id); ok {
		t.Fatal("ciphertext остался")
	}
	if bytes.Contains(cleared.Body.Bytes(), []byte("sample-token")) {
		t.Fatalf("токен в ответе %s", cleared.Body.Bytes())
	}
	removed := request(handler, http.MethodDelete, "/api/v1/ops/tenants/"+id.String(), "")
	if removed.Code != http.StatusNoContent || removed.Body.Len() != 0 {
		t.Fatalf("код %d тело %s", removed.Code, removed.Body.Bytes())
	}
	missing := request(handler, http.MethodGet, "/api/v1/tenants/"+id.String(), "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("код %d тело %s", missing.Code, missing.Body.Bytes())
	}
	assertErrorCode(t, missing.Body.Bytes(), "TENANT_NOT_FOUND", "Тенант не найден")
	repeat := request(handler, http.MethodDelete, "/api/v1/ops/tenants/"+id.String(), "")
	if repeat.Code != http.StatusNotFound {
		t.Fatalf("повтор %d %s", repeat.Code, repeat.Body.Bytes())
	}
	reused := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"shop"}`)
	if reused.Code != http.StatusCreated {
		t.Fatalf("имя после удаления %d %s", reused.Code, reused.Body.Bytes())
	}
}

func TestDBACCore045TraceID(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	handler, _ := newCoreHandler(t, bytes.Repeat([]byte{0x94}, 32), nil)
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
	ready := request(handler, http.MethodGet, "/readyz", "")
	assertTraceUUID(t, ready)
}

func TestDBPatchSetsToken(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	handler, box := newCoreHandler(t, bytes.Repeat([]byte{0x97}, 32), nil)
	id := postTenant(t, handler, "shop", "")
	set := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+id.String(), `{"deploy_token":" next-token "}`)
	if set.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", set.Code, set.Body.Bytes())
	}
	assertTenantBody(t, set.Body.Bytes(), id.String(), "shop", true)
	if bytes.Contains(set.Body.Bytes(), []byte("next-token")) {
		t.Fatalf("токен в ответе %s", set.Body.Bytes())
	}
	ct, ver, ok := loadSecret(t, id)
	if !ok || ver != crypto.VersionCurrent || !strings.HasPrefix(ct, "v1:") || strings.Contains(ct, "next-token") {
		t.Fatalf("колонка %q %d", ct, ver)
	}
	plain, err := box.Decrypt(id, ct, ver)
	if err != nil || plain != "next-token" {
		t.Fatalf("расшифровка %q %v", plain, err)
	}
	cred := request(handler, http.MethodGet, "/internal/tenants/"+id.String()+"/git-credential", "")
	if cred.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", cred.Code, cred.Body.Bytes())
	}
	assertCredential(t, cred.Body.Bytes(), "next-token")
}

func TestDBPatchRenameConflict(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	handler, _ := newCoreHandler(t, bytes.Repeat([]byte{0x96}, 32), nil)
	shopID := postTenant(t, handler, "shop", "")
	payID := postTenant(t, handler, "payments", "")
	same := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+shopID.String(), `{"name":"shop"}`)
	if same.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", same.Code, same.Body.Bytes())
	}
	assertTenantBody(t, same.Body.Bytes(), shopID.String(), "shop", false)
	clash := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+payID.String(), `{"name":" shop "}`)
	if clash.Code != http.StatusConflict {
		t.Fatalf("код %d тело %s", clash.Code, clash.Body.Bytes())
	}
	assertErrorCode(t, clash.Body.Bytes(), "CONFLICT", "Имя уже занято")
	renamed := request(handler, http.MethodPatch, "/api/v1/ops/tenants/"+payID.String(), `{"name":" billing "}`)
	if renamed.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", renamed.Code, renamed.Body.Bytes())
	}
	assertTenantBody(t, renamed.Body.Bytes(), payID.String(), "billing", false)
}

func TestDBDeleteTenantCascadesServices(t *testing.T) {
	requireCore(t)
	resetTenants(t)
	handler, _ := newCoreHandler(t, bytes.Repeat([]byte{0x95}, 32), nil)
	shopID := postTenant(t, handler, "shop", "sample-token")
	paymentsID := postTenant(t, handler, "payments", "")
	auditID := postTenant(t, handler, "audit", "")
	checkout := uuid.New()
	billing := uuid.New()
	srcA := uuid.New()
	srcB := uuid.New()
	nodeCheckout := uuid.New()
	nodeBilling := uuid.New()
	insertPlainService(t, checkout, shopID, "checkout")
	insertPlainService(t, billing, shopID, "billing")
	insertPlainService(t, srcA, paymentsID, "inventory")
	insertPlainService(t, srcB, auditID, "reporter")
	execSQL(t, `INSERT INTO service_alias (service_id, tenant_id, alias) VALUES ($1::uuid, $2::uuid, 'pay-api')`, checkout.String(), shopID.String())
	execSQL(t, `
		INSERT INTO graph_node (id, kind, service_id, tenant_id, label)
		VALUES ($1::uuid, 'service', $2::uuid, $3::uuid, 'checkout')
	`, nodeCheckout.String(), checkout.String(), shopID.String())
	execSQL(t, `
		INSERT INTO graph_node (id, kind, service_id, tenant_id, label)
		VALUES ($1::uuid, 'service', $2::uuid, $3::uuid, 'billing')
	`, nodeBilling.String(), billing.String(), shopID.String())
	execSQL(t, `
		INSERT INTO doc_section (service_id, slug, title, body_md, body_hash)
		VALUES ($1::uuid, 'overview', 'Обзор', 'текст', repeat('a', 64))
	`, checkout.String())
	execSQL(t, `
		INSERT INTO integration (source_service_id, target_service_id, target_node_id, kind, sync_mode, confidence)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'http', 'sync', 'low')
	`, srcA.String(), checkout.String(), nodeCheckout.String())
	execSQL(t, `
		INSERT INTO integration (source_service_id, target_service_id, kind, sync_mode, confidence)
		VALUES ($1::uuid, $2::uuid, 'http', 'sync', 'low')
	`, billing.String(), checkout.String())
	jobB := uuid.New()
	execSQL(t, `
		INSERT INTO job (id, service_id, kind, status, attempt, rerun_requested)
		VALUES ($1::uuid, $2::uuid, 'resolve', 'queued', 1, false)
	`, jobB.String(), srcB.String())
	execSQL(t, `
		INSERT INTO integration (source_service_id, target_service_id, kind, sync_mode, confidence)
		VALUES ($1::uuid, $2::uuid, 'http', 'sync', 'medium')
	`, srcB.String(), billing.String())

	removed := request(handler, http.MethodDelete, "/api/v1/ops/tenants/"+shopID.String(), "")
	if removed.Code != http.StatusNoContent {
		t.Fatalf("код %d тело %s", removed.Code, removed.Body.Bytes())
	}
	trace := assertTraceUUID(t, removed)
	if countQuery(t, `SELECT count(*) FROM service WHERE tenant_id = $1::uuid AND deleted_at IS NULL`, shopID.String()) != 0 {
		t.Fatal("живые сервисы тенанта остались")
	}
	if countQuery(t, `SELECT count(*) FROM service WHERE id = $1::uuid AND deleted_at IS NOT NULL`, checkout.String()) != 1 {
		t.Fatal("checkout не помечен удалённым")
	}
	if countQuery(t, `SELECT count(*) FROM service_alias WHERE tenant_id = $1::uuid`, shopID.String()) != 0 {
		t.Fatal("алиасы остались")
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE tenant_id = $1::uuid`, shopID.String()) != 0 {
		t.Fatal("узлы сервисов остались")
	}
	if countQuery(t, `SELECT count(*) FROM doc_section WHERE service_id = $1::uuid`, checkout.String()) != 0 {
		t.Fatal("документация осталась")
	}
	if countQuery(t, `SELECT count(*) FROM integration WHERE target_service_id IS NOT NULL AND target_service_id IN ($1::uuid, $2::uuid)`, checkout.String(), billing.String()) != 0 {
		t.Fatal("цель интеграции не снята")
	}
	if countQuery(t, `SELECT count(*) FROM job WHERE service_id = $1::uuid AND kind = 'resolve' AND status = 'queued'`, srcA.String()) != 1 {
		t.Fatal("нет job.resolve для внешнего источника")
	}
	if countQuery(t, `SELECT count(*) FROM outbox WHERE service_id = $1::uuid AND routing_key = 'job.resolve' AND exchange = 'daas.jobs' AND state = 'pending'`, srcA.String()) != 1 {
		t.Fatal("нет outbox job.resolve")
	}
	payloadTrace := textQuery(t, `SELECT payload->>'trace_id' FROM outbox WHERE service_id = $1::uuid`, srcA.String())
	payloadAttempt := textQuery(t, `SELECT payload->>'attempt' FROM outbox WHERE service_id = $1::uuid`, srcA.String())
	payloadService := textQuery(t, `SELECT payload->>'service_id' FROM outbox WHERE service_id = $1::uuid`, srcA.String())
	if payloadTrace != trace || payloadAttempt != "1" || payloadService != srcA.String() {
		t.Fatalf("payload trace %s attempt %s service %s", payloadTrace, payloadAttempt, payloadService)
	}
	if !boolQuery(t, `SELECT rerun_requested FROM job WHERE id = $1::uuid`, jobB.String()) {
		t.Fatal("активный resolve не помечен rerun_requested")
	}
	if countQuery(t, `SELECT count(*) FROM job WHERE service_id = $1::uuid AND kind = 'resolve'`, srcB.String()) != 1 {
		t.Fatal("второй resolve создан")
	}
	if countQuery(t, `SELECT count(*) FROM outbox WHERE service_id = $1::uuid`, srcB.String()) != 0 {
		t.Fatal("outbox для уже активного resolve")
	}
	if countQuery(t, `SELECT count(*) FROM service WHERE id = $1::uuid AND deleted_at IS NULL`, srcA.String()) != 1 {
		t.Fatal("чужой сервис удалён")
	}
	got := request(handler, http.MethodGet, "/api/v1/tenants/"+shopID.String(), "")
	if got.Code != http.StatusNotFound {
		t.Fatalf("GET %d", got.Code)
	}
}

func postTenant(t *testing.T, handler http.Handler, name, token string) uuid.UUID {
	t.Helper()
	body := `{"name":"` + name + `"}`
	if token != "" {
		body = `{"name":"` + name + `","deploy_token":"` + token + `"}`
	}
	rec := request(handler, http.MethodPost, "/api/v1/tenants", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%s код %d тело %s", name, rec.Code, rec.Body.Bytes())
	}
	return assertTenantJSON(t, rec.Body.Bytes(), name, token != "")
}

func insertPlainService(t *testing.T, id, tenantID uuid.UUID, name string) {
	t.Helper()
	execSQL(t, `
		INSERT INTO service (id, tenant_id, name, repo_url)
		VALUES ($1::uuid, $2::uuid, $3, 'https://github.com/example/checkout')
	`, id.String(), tenantID.String(), name)
}

func countQuery(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := queryRow(t, query, args...).Scan(&n); err != nil {
		t.Fatal(redactTest(err))
	}
	return n
}

func textQuery(t *testing.T, query string, args ...any) string {
	t.Helper()
	var value string
	if err := queryRow(t, query, args...).Scan(&value); err != nil {
		t.Fatal(redactTest(err))
	}
	return value
}

func boolQuery(t *testing.T, query string, args ...any) bool {
	t.Helper()
	var value bool
	if err := queryRow(t, query, args...).Scan(&value); err != nil {
		t.Fatal(redactTest(err))
	}
	return value
}

func queryRow(t *testing.T, query string, args ...any) pgx.Row {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	conn := connectCore(ctx, t)
	t.Cleanup(func() { _ = conn.Close(ctx) })
	return conn.QueryRow(ctx, query, args...)
}
