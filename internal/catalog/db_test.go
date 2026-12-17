package catalog_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/t1menar/daas-core/internal/catalog"
	"github.com/t1menar/daas-core/internal/identity"
	"github.com/t1menar/daas-core/internal/platform/crypto"
	"github.com/t1menar/daas-core/internal/platform/httpx"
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

func TestDBACCore003CreateQueuesInit(t *testing.T) {
	handler := newDBHandler(t)
	resetCatalog(t)
	tenant := createTenant(t, handler, "shop")
	body := `{
		"name":"checkout",
		"repo_url":"https://github.com/example/checkout",
		"team":"shop",
		"description":"Оформление заказа",
		"aliases":["checkout-svc"],
		"log_groups":[{"system":"loki","selector":"app=checkout","description":"логи оформления"}],
		"links":[],
		"key_env":[{"name":"CHECKOUT_URL","description":"адрес витрины"}]
	}`
	rec := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant+"/services", body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	accepted := decodeAccepted(t, rec.Body.Bytes())
	if accepted.Status != "queued" {
		t.Fatalf("status %s", accepted.Status)
	}
	trace := rec.Header().Get("X-Trace-Id")
	kind, status, attempt := scanJob(t, accepted.JobID)
	if kind != "init" || status != "queued" || attempt != 1 {
		t.Fatalf("job %s %s %d", kind, status, attempt)
	}
	if countQuery(t, `SELECT count(*) FROM job WHERE service_id = $1::uuid`, accepted.ServiceID) != 1 {
		t.Fatal("job не один")
	}
	team := textQuery(t, `SELECT team FROM service WHERE id = $1::uuid`, accepted.ServiceID)
	description := textQuery(t, `SELECT description FROM service WHERE id = $1::uuid`, accepted.ServiceID)
	if team != "shop" || description != "Оформление заказа" {
		t.Fatalf("паспорт %s %s", team, description)
	}
	if countQuery(t, `SELECT count(*) FROM service_alias WHERE service_id = $1::uuid AND tenant_id = $2::uuid AND alias = 'checkout-svc'`, accepted.ServiceID, tenant) != 1 {
		t.Fatal("алиас не записан")
	}
	source := textQuery(t, `SELECT source::text FROM service_log_group WHERE service_id = $1::uuid`, accepted.ServiceID)
	system := textQuery(t, `SELECT system::text FROM service_log_group WHERE service_id = $1::uuid`, accepted.ServiceID)
	selector := textQuery(t, `SELECT selector FROM service_log_group WHERE service_id = $1::uuid`, accepted.ServiceID)
	logText := textQuery(t, `SELECT description FROM service_log_group WHERE service_id = $1::uuid`, accepted.ServiceID)
	if source != "manual" || system != "loki" || selector != "app=checkout" || logText != "логи оформления" {
		t.Fatalf("логи %s %s %s %s", source, system, selector, logText)
	}
	envSource := textQuery(t, `SELECT source::text FROM service_key_env WHERE service_id = $1::uuid`, accepted.ServiceID)
	envName := textQuery(t, `SELECT name FROM service_key_env WHERE service_id = $1::uuid`, accepted.ServiceID)
	envText := textQuery(t, `SELECT description FROM service_key_env WHERE service_id = $1::uuid`, accepted.ServiceID)
	if envSource != "manual" || envName != "CHECKOUT_URL" || envText != "адрес витрины" {
		t.Fatalf("env %s %s %s", envSource, envName, envText)
	}
	if countQuery(t, `SELECT count(*) FROM service_link WHERE service_id = $1::uuid`, accepted.ServiceID) != 0 {
		t.Fatal("пустой links создал строки")
	}
	if countQuery(t, `
		SELECT count(*) FROM outbox
		WHERE service_id = $1::uuid AND routing_key = 'job.init' AND exchange = 'daas.jobs'
		  AND sse_event IS NULL AND state = 'pending' AND expiration_ms IS NULL
		  AND attempts = 0 AND aggregate_type = 'job' AND aggregate_id = $2::uuid
		  AND tenant_id = $3::uuid
	`, accepted.ServiceID, accepted.JobID, tenant) != 1 {
		t.Fatal("нет брокера job.init")
	}
	assertInitPayload(t, accepted, tenant, trace)
	if countQuery(t, `
		SELECT count(*) FROM outbox
		WHERE service_id = $1::uuid AND sse_event = 'job.queued' AND routing_key IS NULL
		  AND exchange IS NULL AND state = 'published' AND aggregate_type = 'job'
		  AND aggregate_id = $2::uuid AND tenant_id = $3::uuid
	`, accepted.ServiceID, accepted.JobID, tenant) != 1 {
		t.Fatal("нет SSE job.queued")
	}
	sseJob := textQuery(t, `SELECT payload->>'job_id' FROM outbox WHERE service_id = $1::uuid AND sse_event = 'job.queued'`, accepted.ServiceID)
	sseKind := textQuery(t, `SELECT payload->>'kind' FROM outbox WHERE service_id = $1::uuid AND sse_event = 'job.queued'`, accepted.ServiceID)
	if sseJob != accepted.JobID || sseKind != "init" {
		t.Fatalf("sse %s %s", sseJob, sseKind)
	}
	if countQuery(t, `SELECT count(*) FROM outbox WHERE service_id = $1::uuid`, accepted.ServiceID) != 2 {
		t.Fatal("outbox не из двух строк")
	}
}

func TestDBACCore004BranchSource(t *testing.T) {
	handler := newDBHandler(t)
	resetCatalog(t)
	tenant := createTenant(t, handler, "shop")
	blank := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant+"/services",
		`{"name":"checkout","repo_url":"https://github.com/example/checkout"}`)
	if blank.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", blank.Code, blank.Body.Bytes())
	}
	first := decodeAccepted(t, blank.Body.Bytes())
	if first.TargetBranch != "" || first.TargetBranchSource != "default" {
		t.Fatalf("ответ %+v", first)
	}
	branch := textQuery(t, `SELECT target_branch FROM service WHERE id = $1::uuid`, first.ServiceID)
	source := textQuery(t, `SELECT target_branch_source::text FROM service WHERE id = $1::uuid`, first.ServiceID)
	if branch != "" || source != "default" {
		t.Fatalf("колонки %q %s", branch, source)
	}
	explicit := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant+"/services",
		`{"name":"billing","repo_url":"https://github.com/example/billing","target_branch":"main"}`)
	if explicit.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", explicit.Code, explicit.Body.Bytes())
	}
	second := decodeAccepted(t, explicit.Body.Bytes())
	if second.TargetBranch != "main" || second.TargetBranchSource != "explicit" {
		t.Fatalf("ответ %+v", second)
	}
	branch = textQuery(t, `SELECT target_branch FROM service WHERE id = $1::uuid`, second.ServiceID)
	source = textQuery(t, `SELECT target_branch_source::text FROM service WHERE id = $1::uuid`, second.ServiceID)
	if branch != "main" || source != "explicit" {
		t.Fatalf("колонки %q %s", branch, source)
	}
}

func TestDBACCore031ListPage(t *testing.T) {
	handler := newDBHandler(t)
	resetCatalog(t)
	shop := createTenant(t, handler, "shop")
	other := createTenant(t, handler, "payments")
	empty := request(handler, http.MethodGet, "/api/v1/tenants/"+shop+"/services?limit=100", "")
	if empty.Code != http.StatusOK {
		t.Fatalf("пустой %d %s", empty.Code, empty.Body.Bytes())
	}
	assertPage(t, empty.Body.Bytes(), nil, "")
	foreign := request(handler, http.MethodPost, "/api/v1/tenants/"+other+"/services",
		`{"name":"billing","repo_url":"https://github.com/example/billing"}`)
	if foreign.Code != http.StatusAccepted {
		t.Fatalf("чужой %d %s", foreign.Code, foreign.Body.Bytes())
	}
	ids := make([]string, 0, 250)
	for i := 0; i < 250; i++ {
		name := "s" + pad3(i)
		body := `{"name":"` + name + `","repo_url":"https://github.com/example/` + name + `"}`
		rec := request(handler, http.MethodPost, "/api/v1/tenants/"+shop+"/services", body)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("создание %d: %d %s", i, rec.Code, rec.Body.Bytes())
		}
		ids = append(ids, decodeAccepted(t, rec.Body.Bytes()).ServiceID)
	}
	sort.Strings(ids)
	first := request(handler, http.MethodGet, "/api/v1/tenants/"+shop+"/services?limit=100", "")
	if first.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", first.Code, first.Body.Bytes())
	}
	page := assertPage(t, first.Body.Bytes(), ids[:100], ids[99])
	if page[0].TenantID != shop || page[0].Staleness != "fresh" || page[0].LatestJobStatus == nil || *page[0].LatestJobStatus != "queued" {
		t.Fatalf("карточка %+v", page[0])
	}
	second := request(handler, http.MethodGet, "/api/v1/tenants/"+shop+"/services?limit=100&cursor="+ids[99], "")
	next := assertPage(t, second.Body.Bytes(), ids[100:200], ids[199])
	seen := map[string]struct{}{}
	for _, id := range ids[:100] {
		seen[id] = struct{}{}
	}
	for _, item := range next {
		if _, ok := seen[item.ID]; ok {
			t.Fatalf("пересечение %s", item.ID)
		}
	}
	third := request(handler, http.MethodGet, "/api/v1/tenants/"+shop+"/services?limit=100&cursor="+ids[199], "")
	assertPage(t, third.Body.Bytes(), ids[200:], "")
	missing := request(handler, http.MethodGet, "/api/v1/tenants/"+uuid.NewString()+"/services", "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("нет тенанта %d %s", missing.Code, missing.Body.Bytes())
	}
	assertErrorCode(t, missing.Body.Bytes(), "TENANT_NOT_FOUND", "Тенант не найден")
}

func TestDBACCore036AliasConflict(t *testing.T) {
	handler := newDBHandler(t)
	resetCatalog(t)
	shop := createTenant(t, handler, "shop")
	ops := createTenant(t, handler, "ops")
	ok := request(handler, http.MethodPost, "/api/v1/tenants/"+shop+"/services",
		`{"name":"checkout","repo_url":"https://github.com/example/checkout","aliases":["pay-api"]}`)
	if ok.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", ok.Code, ok.Body.Bytes())
	}
	checkout := decodeAccepted(t, ok.Body.Bytes())
	clash := request(handler, http.MethodPost, "/api/v1/tenants/"+shop+"/services",
		`{"name":"billing","repo_url":"https://github.com/example/billing","aliases":["pay-api"]}`)
	if clash.Code != http.StatusConflict {
		t.Fatalf("код %d тело %s", clash.Code, clash.Body.Bytes())
	}
	assertFieldCode(t, clash.Body.Bytes(), "CONFLICT", "Алиас уже занят", "aliases")
	if countQuery(t, `SELECT count(*) FROM service WHERE tenant_id = $1::uuid AND deleted_at IS NULL`, shop) != 1 {
		t.Fatal("вторая строка сервиса создана")
	}
	other := request(handler, http.MethodPost, "/api/v1/tenants/"+ops+"/services",
		`{"name":"billing","repo_url":"https://github.com/example/billing","aliases":["pay-api"]}`)
	if other.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", other.Code, other.Body.Bytes())
	}
	opsID := decodeAccepted(t, other.Body.Bytes()).ServiceID
	if countQuery(t, `SELECT count(*) FROM service_alias WHERE service_id = $1::uuid AND tenant_id = $2::uuid AND alias = 'pay-api'`, opsID, ops) != 1 {
		t.Fatal("алиас ops не записан")
	}
	if countQuery(t, `SELECT count(*) FROM service_alias WHERE service_id = $1::uuid AND alias = 'pay-api'`, checkout.ServiceID) != 1 {
		t.Fatal("алиас shop пропал")
	}
	byName := request(handler, http.MethodPost, "/api/v1/tenants/"+shop+"/services",
		`{"name":"inventory","repo_url":"https://github.com/example/inventory","aliases":["checkout"]}`)
	if byName.Code != http.StatusConflict {
		t.Fatalf("имя %d %s", byName.Code, byName.Body.Bytes())
	}
	assertFieldCode(t, byName.Body.Bytes(), "CONFLICT", "Алиас уже занят", "aliases")
	if countQuery(t, `SELECT count(*) FROM service WHERE tenant_id = $1::uuid AND deleted_at IS NULL`, shop) != 1 {
		t.Fatal("сервис с чужим именем в алиасе создан")
	}
	same := request(handler, http.MethodPost, "/api/v1/tenants/"+ops+"/services",
		`{"name":"pay-api","repo_url":"https://github.com/example/pay"}`)
	if same.Code != http.StatusConflict {
		t.Fatalf("имя алиаса %d %s", same.Code, same.Body.Bytes())
	}
	assertErrorCode(t, same.Body.Bytes(), "CONFLICT", "Имя уже занято")
	if countQuery(t, `SELECT count(*) FROM service WHERE tenant_id = $1::uuid AND deleted_at IS NULL`, ops) != 1 {
		t.Fatal("ops получил вторую строку")
	}
}

func TestDBACCore042RepoValidation(t *testing.T) {
	handler := newDBHandler(t)
	resetCatalog(t)
	tenant := createTenant(t, handler, "shop")
	cases := []struct {
		body  string
		field string
	}{
		{`{"name":"checkout","repo_url":"http://example.com/a"}`, "repo_url"},
		{`{"name":"checkout","repo_url":"https://github.com/example/checkout","repo_path":"../x"}`, "repo_path"},
		{`{"name":"checkout","repo_url":"https://github.com/example/../checkout"}`, "repo_url"},
		{`{"name":"checkout","repo_url":"file:///demo/a/../b"}`, "repo_url"},
	}
	for _, item := range cases {
		rec := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant+"/services", item.body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("тело %s код %d ответ %s", item.body, rec.Code, rec.Body.Bytes())
		}
		assertField(t, rec.Body.Bytes(), item.field)
		if countQuery(t, `SELECT count(*) FROM service WHERE tenant_id = $1::uuid`, tenant) != 0 {
			t.Fatal("сервис записан")
		}
	}
	file := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant+"/services",
		`{"name":"checkout","repo_url":"file:///demo/a-checkout"}`)
	if file.Code != http.StatusAccepted {
		t.Fatalf("file %d %s", file.Code, file.Body.Bytes())
	}
	stored := textQuery(t, `SELECT repo_url FROM service WHERE tenant_id = $1::uuid`, tenant)
	if stored != "file:///demo/a-checkout" {
		t.Fatalf("url %s", stored)
	}
}

func TestDBACCore043DeleteTwice(t *testing.T) {
	handler := newDBHandler(t)
	resetCatalog(t)
	shop := createTenant(t, handler, "shop")
	target := request(handler, http.MethodPost, "/api/v1/tenants/"+shop+"/services",
		`{"name":"checkout","repo_url":"https://github.com/example/checkout","aliases":["pay-api"]}`)
	if target.Code != http.StatusAccepted {
		t.Fatalf("цель %d %s", target.Code, target.Body.Bytes())
	}
	checkout := decodeAccepted(t, target.Body.Bytes())
	source := request(handler, http.MethodPost, "/api/v1/tenants/"+shop+"/services",
		`{"name":"inventory","repo_url":"https://github.com/example/inventory"}`)
	if source.Code != http.StatusAccepted {
		t.Fatalf("источник %d %s", source.Code, source.Body.Bytes())
	}
	inventory := decodeAccepted(t, source.Body.Bytes())
	node := uuid.New()
	execSQL(t, `
		INSERT INTO graph_node (id, kind, service_id, tenant_id, label)
		VALUES ($1::uuid, 'service', $2::uuid, $3::uuid, 'checkout')
	`, node.String(), checkout.ServiceID, shop)
	execSQL(t, `
		INSERT INTO doc_section (service_id, slug, title, body_md, body_hash)
		VALUES ($1::uuid, 'overview', 'Обзор', 'текст', repeat('a', 64))
	`, checkout.ServiceID)
	execSQL(t, `
		INSERT INTO integration (source_service_id, target_service_id, target_node_id, kind, sync_mode, confidence)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'http', 'sync', 'high')
	`, inventory.ServiceID, checkout.ServiceID, node.String())
	removed := request(handler, http.MethodDelete, "/api/v1/ops/services/"+checkout.ServiceID, "")
	if removed.Code != http.StatusNoContent || removed.Body.Len() != 0 {
		t.Fatalf("код %d тело %s", removed.Code, removed.Body.Bytes())
	}
	trace := removed.Header().Get("X-Trace-Id")
	if countQuery(t, `SELECT count(*) FROM service WHERE id = $1::uuid AND deleted_at IS NOT NULL`, checkout.ServiceID) != 1 {
		t.Fatal("deleted_at пуст")
	}
	if countQuery(t, `SELECT count(*) FROM service_alias WHERE service_id = $1::uuid`, checkout.ServiceID) != 0 {
		t.Fatal("алиас остался")
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE service_id = $1::uuid AND kind = 'service'`, checkout.ServiceID) != 0 {
		t.Fatal("узел сервиса остался")
	}
	if countQuery(t, `SELECT count(*) FROM doc_section WHERE service_id = $1::uuid`, checkout.ServiceID) != 1 {
		t.Fatal("документация удалена вместе с сервисом")
	}
	if countQuery(t, `SELECT count(*) FROM integration WHERE source_service_id = $1::uuid AND target_service_id IS NULL`, inventory.ServiceID) != 1 {
		t.Fatal("цель интеграции не снята")
	}
	if countQuery(t, `SELECT count(*) FROM job WHERE service_id = $1::uuid AND kind = 'resolve' AND status = 'queued'`, inventory.ServiceID) != 1 {
		t.Fatal("нет job.resolve")
	}
	if countQuery(t, `
		SELECT count(*) FROM outbox
		WHERE service_id = $1::uuid AND routing_key = 'job.resolve' AND exchange = 'daas.jobs' AND state = 'pending'
	`, inventory.ServiceID) != 1 {
		t.Fatal("нет outbox job.resolve")
	}
	payloadTrace := textQuery(t, `SELECT payload->>'trace_id' FROM outbox WHERE service_id = $1::uuid AND routing_key = 'job.resolve'`, inventory.ServiceID)
	payloadService := textQuery(t, `SELECT payload->>'service_id' FROM outbox WHERE service_id = $1::uuid AND routing_key = 'job.resolve'`, inventory.ServiceID)
	payloadAttempt := textQuery(t, `SELECT payload->>'attempt' FROM outbox WHERE service_id = $1::uuid AND routing_key = 'job.resolve'`, inventory.ServiceID)
	if payloadTrace != trace || payloadService != inventory.ServiceID || payloadAttempt != "1" {
		t.Fatalf("resolve payload %s %s %s", payloadTrace, payloadService, payloadAttempt)
	}
	list := request(handler, http.MethodGet, "/api/v1/tenants/"+shop+"/services", "")
	items := assertPage(t, list.Body.Bytes(), []string{inventory.ServiceID}, "")
	if len(items) != 1 {
		t.Fatal("удалённый в списке")
	}
	repeat := request(handler, http.MethodDelete, "/api/v1/ops/services/"+checkout.ServiceID, "")
	if repeat.Code != http.StatusNotFound {
		t.Fatalf("повтор %d %s", repeat.Code, repeat.Body.Bytes())
	}
	assertErrorCode(t, repeat.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	reused := request(handler, http.MethodPost, "/api/v1/tenants/"+shop+"/services",
		`{"name":"checkout","repo_url":"https://github.com/example/checkout","aliases":["pay-api"]}`)
	if reused.Code != http.StatusAccepted {
		t.Fatalf("повтор имени %d %s", reused.Code, reused.Body.Bytes())
	}
}

func TestDBDeleteRerunsActiveResolve(t *testing.T) {
	handler := newDBHandler(t)
	resetCatalog(t)
	shop := createTenant(t, handler, "shop")
	target := postService(t, handler, shop, `{"name":"checkout","repo_url":"https://github.com/example/checkout"}`)
	source := postService(t, handler, shop, `{"name":"inventory","repo_url":"https://github.com/example/inventory"}`)
	resolveID := uuid.New()
	execSQL(t, `
		INSERT INTO job (id, service_id, kind, status, attempt, rerun_requested)
		VALUES ($1::uuid, $2::uuid, 'resolve', 'queued', 1, false)
	`, resolveID.String(), source.ServiceID)
	execSQL(t, `
		INSERT INTO integration (source_service_id, target_service_id, kind, sync_mode, confidence)
		VALUES ($1::uuid, $2::uuid, 'http', 'sync', 'medium')
	`, source.ServiceID, target.ServiceID)
	removed := request(handler, http.MethodDelete, "/api/v1/ops/services/"+target.ServiceID, "")
	if removed.Code != http.StatusNoContent {
		t.Fatalf("код %d тело %s", removed.Code, removed.Body.Bytes())
	}
	if !boolQuery(t, `SELECT rerun_requested FROM job WHERE id = $1::uuid`, resolveID.String()) {
		t.Fatal("активный resolve не помечен")
	}
	if countQuery(t, `SELECT count(*) FROM job WHERE service_id = $1::uuid AND kind = 'resolve'`, source.ServiceID) != 1 {
		t.Fatal("второй resolve создан")
	}
	if countQuery(t, `SELECT count(*) FROM outbox WHERE service_id = $1::uuid AND routing_key = 'job.resolve'`, source.ServiceID) != 0 {
		t.Fatal("outbox для уже активного resolve")
	}
}

func assertInitPayload(t *testing.T, accepted acceptedBody, tenant, trace string) {
	t.Helper()
	var raw []byte
	if err := queryRow(t, `
		SELECT payload FROM outbox WHERE service_id = $1::uuid AND routing_key = 'job.init'
	`, accepted.ServiceID).Scan(&raw); err != nil {
		t.Fatal(redactTest(err))
	}
	var payload struct {
		JobID     string `json:"job_id"`
		ServiceID string `json:"service_id"`
		TenantID  string `json:"tenant_id"`
		Kind      string `json:"kind"`
		Attempt   int    `json:"attempt"`
		TraceID   string `json:"trace_id"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		t.Fatalf("payload %s: %v", raw, err)
	}
	if payload.JobID != accepted.JobID || payload.ServiceID != accepted.ServiceID || payload.TenantID != tenant ||
		payload.Kind != "init" || payload.Attempt != 1 || payload.TraceID != trace {
		t.Fatalf("payload %+v", payload)
	}
}

func postService(t *testing.T, handler http.Handler, tenant, body string) acceptedBody {
	t.Helper()
	rec := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant+"/services", body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	return decodeAccepted(t, rec.Body.Bytes())
}

func createTenant(t *testing.T, handler http.Handler, name string) string {
	t.Helper()
	rec := request(handler, http.MethodPost, "/api/v1/tenants", `{"name":"`+name+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%s код %d тело %s", name, rec.Code, rec.Body.Bytes())
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if _, err := uuid.Parse(body.ID); err != nil {
		t.Fatalf("id %s", body.ID)
	}
	return body.ID
}

func newDBHandler(t *testing.T) http.Handler {
	t.Helper()
	requireCore(t)
	box, err := crypto.New(bytesRepeat(32), nil)
	if err != nil {
		t.Fatal(err)
	}
	tenants := identity.NewService(identity.NewRepo(coreDSN), box)
	services := catalog.NewService(catalog.NewRepo(coreDSN))
	return httpx.New(httpx.Deps{
		Mount: func(mux *http.ServeMux) {
			identity.Mount(mux, tenants)
			catalog.Mount(mux, services)
		},
	})
}

func bytesRepeat(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = 0x31
	}
	return out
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

func resetCatalog(t *testing.T) {
	t.Helper()
	execSQL(t, `DELETE FROM outbox`)
	execSQL(t, `DELETE FROM service`)
	execSQL(t, `DELETE FROM tenant`)
}

func scanJob(t *testing.T, id string) (string, string, int) {
	t.Helper()
	var kind, status string
	var attempt int
	if err := queryRow(t, `SELECT kind::text, status::text, attempt FROM job WHERE id = $1::uuid`, id).Scan(&kind, &status, &attempt); err != nil {
		t.Fatal(redactTest(err))
	}
	return kind, status, attempt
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

func queryRow(t *testing.T, query string, args ...any) pgx.Row {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	conn := connectCore(ctx, t)
	t.Cleanup(func() { _ = conn.Close(ctx) })
	return conn.QueryRow(ctx, query, args...)
}

func connectCore(ctx context.Context, t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, coreDSN)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	return conn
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
	dbName := fmt.Sprintf("daas_svc_%d", time.Now().UnixNano())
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
