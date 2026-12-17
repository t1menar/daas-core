package catalog_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDBACCore012PassportManualAndAuto(t *testing.T) {
	handler := newDBHandler(t)
	resetCatalog(t)
	t.Setenv("PASSPORT_CANARY", "passport-env-canary-77")
	shop := createTenantToken(t, handler, "shop", "sample-token-passport-9f3a")
	payments := createTenantToken(t, handler, "payments", "other-token-passport-1c2d")
	checkout := createCheckout(t, handler, shop)
	billing := postService(t, handler, payments, `{
		"name":"billing",
		"repo_url":"https://github.com/example/billing",
		"links":[{"title":"Чужой","url":"https://payments.example/only","kind":"other"}],
		"key_env":[{"name":"PAY_SECRET","description":"секрет, значение не сохраняется"}]
	}`)
	seedCheckoutFacts(t, checkout.ServiceID)
	execSQL(t, `
		INSERT INTO fingerprint (service_id, kind, value)
		VALUES ($1::uuid, 'http_host', 'postgres://user:other-secret@db/pay')
	`, billing.ServiceID)

	cols := textList(t, `
		SELECT column_name FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'service_key_env'
		ORDER BY ordinal_position
	`)
	if strings.Join(cols, ",") != "id,service_id,source,name,description" {
		t.Fatalf("колонки service_key_env: %v", cols)
	}

	rec := request(handler, http.MethodGet, "/api/v1/services/"+checkout.ServiceID+"/passport", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	if rec.Header().Get("X-Trace-Id") == "" {
		t.Fatal("нет trace")
	}
	body := decodePassport(t, rec.Body.Bytes())
	if body.ServiceID != checkout.ServiceID || body.TenantID != shop || body.TenantName != "shop" || body.Name != "checkout" {
		t.Fatalf("шапка %+v", body)
	}
	if body.Team != "shop" || body.Description != "Оформление заказа" || body.TargetBranchSource != "default" || body.Staleness != "fresh" {
		t.Fatalf("сервис %+v", body)
	}
	if body.StalenessReason != nil || body.LastDocumentedSHA != nil {
		t.Fatalf("пустые поля %+v %+v", body.StalenessReason, body.LastDocumentedSHA)
	}
	if len(body.Stack) != 1 || body.Stack[0].Name != "go" || body.Stack[0].Version != "1.23" {
		t.Fatalf("стек %+v", body.Stack)
	}
	if len(body.Databases) != 1 || body.Databases[0].Engine != "postgresql" || body.Databases[0].Name != "checkout" || body.Databases[0].Description != "Заказы" {
		t.Fatalf("базы %+v", body.Databases)
	}
	if len(body.Brokers) != 1 || body.Brokers[0].Kind != "topic" || body.Brokers[0].Name != "stock.reserved" || body.Brokers[0].Description != "Резерв" {
		t.Fatalf("брокеры %+v", body.Brokers)
	}
	assertLink(t, body, "manual", "readme", "Вики", "https://wiki.example/checkout")
	assertLink(t, body, "auto", "repo", "Репозиторий", "https://github.com/example/checkout")
	assertLog(t, body, "manual", "loki", "app=checkout", "логи оформления")
	assertLog(t, body, "auto", "elk", "app=auto", "авто")
	assertEnv(t, body, "manual", "CHECKOUT_URL", "адрес витрины")
	assertEnv(t, body, "auto", "API_TOKEN", "секрет, значение не сохраняется")
	if body.LogGroups[0].Source != "manual" || body.KeyEnv[0].Source != "manual" || body.Links[0].Source != "manual" {
		t.Fatalf("порядок source %+v", body)
	}
	banned := []string{
		"fp-s3cr3t",
		"other-secret",
		"passport-env-canary-77",
		"sample-token-passport-9f3a",
		"other-token-passport-1c2d",
		"postgres://",
		"v1:",
		"change-me",
		"https://payments.example/only",
		"PAY_SECRET",
		os.Getenv("DAAS_TEST_DATABASE_URL"),
	}
	assertNoSecrets(t, rec.Body.Bytes(), banned...)

	other := request(handler, http.MethodGet, "/api/v1/services/"+billing.ServiceID+"/passport", "")
	if other.Code != http.StatusOK {
		t.Fatalf("чужой %d %s", other.Code, other.Body.Bytes())
	}
	otherBody := decodePassport(t, other.Body.Bytes())
	if otherBody.TenantID != payments || otherBody.TenantName != "payments" {
		t.Fatalf("тенант %+v", otherBody)
	}
	assertNoSecrets(t, other.Body.Bytes(), "https://wiki.example/checkout", "CHECKOUT_URL", "fp-s3cr3t", "app=checkout", "sample-token-passport-9f3a")
	assertLink(t, otherBody, "manual", "other", "Чужой", "https://payments.example/only")

	missing := request(handler, http.MethodGet, "/api/v1/services/"+uuid.NewString()+"/passport", "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("нет сервиса %d %s", missing.Code, missing.Body.Bytes())
	}
	assertErrorCode(t, missing.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	bad := request(handler, http.MethodGet, "/api/v1/services/not-a-uuid/passport", "")
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("uuid %d %s", bad.Code, bad.Body.Bytes())
	}
	assertField(t, bad.Body.Bytes(), "serviceId")

	execSQL(t, `
		UPDATE service
		SET staleness = 'stale', staleness_reason = 'no_commits',
		    last_documented_sha = '0123456789abcdef0123456789abcdef01234567'
		WHERE id = $1::uuid
	`, checkout.ServiceID)
	stale := decodePassport(t, request(handler, http.MethodGet, "/api/v1/services/"+checkout.ServiceID+"/passport", "").Body.Bytes())
	if stale.Staleness != "stale" || stale.StalenessReason == nil || *stale.StalenessReason != "no_commits" {
		t.Fatalf("устаревание %+v", stale)
	}
	if stale.LastDocumentedSHA == nil || *stale.LastDocumentedSHA != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("sha %+v", stale.LastDocumentedSHA)
	}
	assertNoSecrets(t, mustPassportRaw(t, handler, checkout.ServiceID), banned...)

	removed := request(handler, http.MethodDelete, "/api/v1/ops/services/"+checkout.ServiceID, "")
	if removed.Code != http.StatusNoContent {
		t.Fatalf("удаление %d %s", removed.Code, removed.Body.Bytes())
	}
	gone := request(handler, http.MethodGet, "/api/v1/services/"+checkout.ServiceID+"/passport", "")
	if gone.Code != http.StatusNotFound {
		t.Fatalf("удалённый %d %s", gone.Code, gone.Body.Bytes())
	}
	assertErrorCode(t, gone.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	if request(handler, http.MethodGet, "/api/v1/services/"+billing.ServiceID+"/passport", "").Code != http.StatusOK {
		t.Fatal("чужой паспорт пропал")
	}

	audit := createTenant(t, handler, "audit")
	kept := postService(t, handler, audit, `{"name":"reporter","repo_url":"https://github.com/example/reporter"}`)
	execSQL(t, `UPDATE tenant SET deleted_at = now() WHERE id = $1::uuid`, audit)
	if countQuery(t, `SELECT count(*) FROM service WHERE id = $1::uuid AND deleted_at IS NULL`, kept.ServiceID) != 1 {
		t.Fatal("сервис тенанта не должен был удалиться этим апдейтом")
	}
	hidden := request(handler, http.MethodGet, "/api/v1/services/"+kept.ServiceID+"/passport", "")
	if hidden.Code != http.StatusNotFound {
		t.Fatalf("тенант удалён %d %s", hidden.Code, hidden.Body.Bytes())
	}
	assertErrorCode(t, hidden.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	if request(handler, http.MethodGet, "/api/v1/services/"+billing.ServiceID+"/passport", "").Code != http.StatusOK {
		t.Fatal("payments задет удалением audit")
	}
}

func TestDBACCore040PatchLogGroups(t *testing.T) {
	handler := newDBHandler(t)
	resetCatalog(t)
	shop := createTenant(t, handler, "shop")
	checkout := createCheckout(t, handler, shop)
	seedCheckoutFacts(t, checkout.ServiceID)
	jobsBefore := countQuery(t, `SELECT count(*) FROM job WHERE service_id = $1::uuid`, checkout.ServiceID)
	outboxBefore := countQuery(t, `SELECT count(*) FROM outbox WHERE service_id = $1::uuid`, checkout.ServiceID)

	rec := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{
		"log_groups":[{"system":"manual","selector":"app=new","description":"новая группа"}],
		"target_branch":"develop"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	body := decodePassport(t, rec.Body.Bytes())
	if body.TargetBranch != "develop" || body.TargetBranchSource != "explicit" {
		t.Fatalf("ветка %+v", body)
	}
	assertLog(t, body, "manual", "manual", "app=new", "новая группа")
	assertLog(t, body, "auto", "elk", "app=auto", "авто")
	if hasLog(body, "app=checkout") {
		t.Fatal("старая manual-группа осталась")
	}
	assertLink(t, body, "manual", "readme", "Вики", "https://wiki.example/checkout")
	assertEnv(t, body, "manual", "CHECKOUT_URL", "адрес витрины")
	assertEnv(t, body, "auto", "API_TOKEN", "секрет, значение не сохраняется")
	if countQuery(t, `SELECT count(*) FROM service_log_group WHERE service_id = $1::uuid AND source = 'manual'`, checkout.ServiceID) != 1 {
		t.Fatal("manual-группа не одна")
	}
	if countQuery(t, `SELECT count(*) FROM service_log_group WHERE service_id = $1::uuid AND source = 'auto' AND selector = 'app=auto'`, checkout.ServiceID) != 1 {
		t.Fatal("auto-группа пропала")
	}
	if textQuery(t, `SELECT target_branch FROM service WHERE id = $1::uuid`, checkout.ServiceID) != "develop" {
		t.Fatal("ветка в базе не develop")
	}
	if textQuery(t, `SELECT target_branch_source::text FROM service WHERE id = $1::uuid`, checkout.ServiceID) != "explicit" {
		t.Fatal("source не explicit")
	}
	if countQuery(t, `SELECT count(*) FROM job WHERE service_id = $1::uuid`, checkout.ServiceID) != jobsBefore {
		t.Fatal("PATCH поставил job")
	}
	if countQuery(t, `SELECT count(*) FROM outbox WHERE service_id = $1::uuid`, checkout.ServiceID) != outboxBefore {
		t.Fatal("PATCH поставил outbox")
	}
	got := request(handler, http.MethodGet, "/api/v1/services/"+checkout.ServiceID+"/passport", "")
	if got.Code != http.StatusOK || string(got.Body.Bytes()) != string(rec.Body.Bytes()) {
		t.Fatalf("GET отличается от PATCH: %s vs %s", got.Body.Bytes(), rec.Body.Bytes())
	}
	assertNoSecrets(t, rec.Body.Bytes(), "fp-s3cr3t", "postgres://", "change-me", os.Getenv("DAAS_TEST_DATABASE_URL"))

	teamOnly := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{"team":"payments"}`)
	if teamOnly.Code != http.StatusOK {
		t.Fatalf("team %d %s", teamOnly.Code, teamOnly.Body.Bytes())
	}
	teamBody := decodePassport(t, teamOnly.Body.Bytes())
	if teamBody.Team != "payments" || teamBody.TargetBranch != "develop" || hasLog(teamBody, "app=checkout") {
		t.Fatalf("team %+v", teamBody)
	}
	assertLog(t, teamBody, "auto", "elk", "app=auto", "авто")
	assertLog(t, teamBody, "manual", "manual", "app=new", "новая группа")

	cleared := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{"log_groups":[]}`)
	if cleared.Code != http.StatusOK {
		t.Fatalf("пусто %d %s", cleared.Code, cleared.Body.Bytes())
	}
	if countQuery(t, `SELECT count(*) FROM service_log_group WHERE service_id = $1::uuid AND source = 'manual'`, checkout.ServiceID) != 0 {
		t.Fatal("пустой список не стёр manual")
	}
	if countQuery(t, `SELECT count(*) FROM service_log_group WHERE service_id = $1::uuid AND source = 'auto'`, checkout.ServiceID) != 1 {
		t.Fatal("пустой список задел auto")
	}

	links := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{
		"links":[{"title":"Сваггер","url":"https://wiki.example/swagger","kind":"swagger"}]
	}`)
	if links.Code != http.StatusOK {
		t.Fatalf("links %d %s", links.Code, links.Body.Bytes())
	}
	if countQuery(t, `SELECT count(*) FROM service_link WHERE service_id = $1::uuid AND source = 'manual' AND url = 'https://wiki.example/checkout'`, checkout.ServiceID) != 0 {
		t.Fatal("старая ссылка осталась")
	}
	if countQuery(t, `SELECT count(*) FROM service_link WHERE service_id = $1::uuid AND source = 'auto' AND kind = 'repo'`, checkout.ServiceID) != 1 {
		t.Fatal("auto-ссылка пропала")
	}

	envs := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{
		"key_env":[{"name":"NEW_FLAG","description":"флаг"}]
	}`)
	if envs.Code != http.StatusOK {
		t.Fatalf("env %d %s", envs.Code, envs.Body.Bytes())
	}
	if countQuery(t, `SELECT count(*) FROM service_key_env WHERE service_id = $1::uuid AND name = 'CHECKOUT_URL'`, checkout.ServiceID) != 0 {
		t.Fatal("старый manual env остался")
	}
	if countQuery(t, `SELECT count(*) FROM service_key_env WHERE service_id = $1::uuid AND source = 'auto' AND name = 'API_TOKEN'`, checkout.ServiceID) != 1 {
		t.Fatal("auto env пропал")
	}
	clash := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{
		"key_env":[{"name":"API_TOKEN","description":"нельзя затереть auto"}]
	}`)
	if clash.Code != http.StatusBadRequest {
		t.Fatalf("конфликт env %d %s", clash.Code, clash.Body.Bytes())
	}
	assertField(t, clash.Body.Bytes(), "key_env")
	if countQuery(t, `SELECT count(*) FROM service_key_env WHERE service_id = $1::uuid AND source = 'manual' AND name = 'NEW_FLAG'`, checkout.ServiceID) != 1 {
		t.Fatal("конфликт env затёр manual")
	}

	postService(t, handler, shop, `{"name":"billing","repo_url":"https://github.com/example/billing","aliases":["taken"]}`)
	aliasClash := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{"aliases":["taken"]}`)
	if aliasClash.Code != http.StatusConflict {
		t.Fatalf("алиас %d %s", aliasClash.Code, aliasClash.Body.Bytes())
	}
	assertFieldCode(t, aliasClash.Body.Bytes(), "CONFLICT", "Алиас уже занят", "aliases")
	if countQuery(t, `SELECT count(*) FROM service_alias WHERE service_id = $1::uuid AND alias = 'pay-api'`, checkout.ServiceID) != 1 {
		t.Fatal("конфликт алиаса стёр прежний набор")
	}
	ops := createTenant(t, handler, "ops")
	postService(t, handler, ops, `{"name":"inventory","repo_url":"https://github.com/example/inventory","aliases":["outside"]}`)
	renamed := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{"aliases":["checkout","outside"]}`)
	if renamed.Code != http.StatusOK {
		t.Fatalf("замена %d %s", renamed.Code, renamed.Body.Bytes())
	}
	if countQuery(t, `SELECT count(*) FROM service_alias WHERE service_id = $1::uuid`, checkout.ServiceID) != 1 {
		t.Fatal("алиас имени записан или набор не заменён")
	}
	if textQuery(t, `SELECT alias FROM service_alias WHERE service_id = $1::uuid`, checkout.ServiceID) != "outside" {
		t.Fatal("алиас не outside")
	}
	if countQuery(t, `SELECT count(*) FROM service_alias WHERE tenant_id = $1::uuid AND alias = 'outside'`, ops) != 1 {
		t.Fatal("чужой алиас стёрт")
	}

	unknown := request(handler, http.MethodPatch, "/api/v1/ops/services/"+uuid.NewString(), `{"team":"x"}`)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("нет сервиса %d %s", unknown.Code, unknown.Body.Bytes())
	}
	assertErrorCode(t, unknown.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
}

func createTenantToken(t *testing.T, handler http.Handler, name, token string) string {
	t.Helper()
	rec := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"`+name+`","deploy_token":"`+token+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%s код %d тело %s", name, rec.Code, rec.Body.Bytes())
	}
	var body struct {
		ID             string `json:"id"`
		DeployTokenSet bool   `json:"deploy_token_set"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.DeployTokenSet {
		t.Fatal("токен не записан")
	}
	if strings.Contains(rec.Body.String(), token) {
		t.Fatal("ответ создания содержит токен")
	}
	return body.ID
}

func seedCheckoutFacts(t *testing.T, serviceID string) {
	t.Helper()
	execSQL(t, `
		INSERT INTO service_link (service_id, source, kind, title, url)
		VALUES ($1::uuid, 'auto', 'repo', 'Репозиторий', 'https://github.com/example/checkout')
	`, serviceID)
	execSQL(t, `
		INSERT INTO service_log_group (service_id, source, system, selector, description)
		VALUES ($1::uuid, 'auto', 'elk', 'app=auto', 'авто')
	`, serviceID)
	execSQL(t, `
		INSERT INTO service_key_env (service_id, source, name, description)
		VALUES ($1::uuid, 'auto', 'API_TOKEN', 'секрет, значение не сохраняется')
	`, serviceID)
	execSQL(t, `
		INSERT INTO service_stack (service_id, name, version)
		VALUES ($1::uuid, 'go', '1.23')
	`, serviceID)
	execSQL(t, `
		INSERT INTO service_database (service_id, engine, name, description)
		VALUES ($1::uuid, 'postgresql', 'checkout', 'Заказы')
	`, serviceID)
	execSQL(t, `
		INSERT INTO service_broker_resource (service_id, kind, name, description)
		VALUES ($1::uuid, 'topic', 'stock.reserved', 'Резерв')
	`, serviceID)
	execSQL(t, `
		INSERT INTO fingerprint (service_id, kind, value)
		VALUES ($1::uuid, 'http_host', 'postgres://user:fp-s3cr3t@db/app')
	`, serviceID)
}

func mustPassportRaw(t *testing.T, handler http.Handler, id string) []byte {
	t.Helper()
	rec := request(handler, http.MethodGet, "/api/v1/services/"+id+"/passport", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	return rec.Body.Bytes()
}

func textList(t *testing.T, query string, args ...any) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := connectCore(ctx, t)
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, query, args...)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(redactTest(err))
		}
		out = append(out, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(redactTest(err))
	}
	return out
}
