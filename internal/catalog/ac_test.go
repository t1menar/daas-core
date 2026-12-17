package catalog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/catalog"
	"github.com/t1menar/daas-core/internal/platform/httpx"
)

func TestACCore003CreateQueuesInit(t *testing.T) {
	store := newMem()
	tenant := uuid.New()
	store.addTenant(tenant)
	handler := mountCatalog(catalog.NewService(store))
	body := `{
		"name":"checkout",
		"repo_url":"https://github.com/example/checkout",
		"team":"shop",
		"description":"Оформление заказа",
		"aliases":["checkout-svc","checkout-svc"],
		"log_groups":[{"system":"loki","selector":"app=checkout","description":"логи оформления"}],
		"links":[],
		"key_env":[{"name":"CHECKOUT_URL","description":"адрес витрины"}]
	}`
	rec := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant.String()+"/services", body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	accepted := decodeAccepted(t, rec.Body.Bytes())
	if accepted.Status != "queued" || accepted.ServiceID == "" || accepted.JobID == "" {
		t.Fatalf("ответ %+v", accepted)
	}
	trace := rec.Header().Get("X-Trace-Id")
	if trace == "" {
		t.Fatal("нет trace")
	}
	saved, ok := store.snapshot(uuid.MustParse(accepted.ServiceID))
	if !ok {
		t.Fatal("сервис не записан")
	}
	if saved.Job.ID.String() != accepted.JobID || saved.Job.Kind != "init" || saved.Job.Status != "queued" || saved.Job.Attempt != 1 {
		t.Fatalf("job %+v", saved.Job)
	}
	if saved.Team != "shop" || saved.Description != "Оформление заказа" {
		t.Fatalf("паспорт %+v", saved)
	}
	if len(saved.Aliases) != 1 || saved.Aliases[0] != "checkout-svc" {
		t.Fatalf("алиасы %+v", saved.Aliases)
	}
	if len(saved.Links) != 0 {
		t.Fatalf("пустой links создал строки %+v", saved.Links)
	}
	if len(saved.LogGroups) != 1 || saved.LogGroups[0].Source != "manual" || saved.LogGroups[0].System != "loki" || saved.LogGroups[0].Selector != "app=checkout" {
		t.Fatalf("логи %+v", saved.LogGroups)
	}
	if len(saved.KeyEnv) != 1 || saved.KeyEnv[0].Source != "manual" || saved.KeyEnv[0].Name != "CHECKOUT_URL" || saved.KeyEnv[0].Description != "адрес витрины" {
		t.Fatalf("env %+v", saved.KeyEnv)
	}
	assertInitOutbox(t, saved, accepted, tenant, trace)
}

func TestACCore004BranchSource(t *testing.T) {
	store := newMem()
	tenant := uuid.New()
	store.addTenant(tenant)
	handler := mountCatalog(catalog.NewService(store))
	blank := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant.String()+"/services",
		`{"name":"checkout","repo_url":"https://github.com/example/checkout"}`)
	if blank.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", blank.Code, blank.Body.Bytes())
	}
	first := decodeAccepted(t, blank.Body.Bytes())
	if first.TargetBranch != "" || first.TargetBranchSource != "default" || first.Status != "queued" {
		t.Fatalf("пустая ветка %+v", first)
	}
	saved, ok := store.snapshot(uuid.MustParse(first.ServiceID))
	if !ok || saved.TargetBranch != "" || saved.TargetBranchSource != "default" {
		t.Fatalf("запись %+v", saved)
	}
	explicit := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant.String()+"/services",
		`{"name":"billing","repo_url":"https://github.com/example/billing","target_branch":"main"}`)
	if explicit.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", explicit.Code, explicit.Body.Bytes())
	}
	second := decodeAccepted(t, explicit.Body.Bytes())
	if second.TargetBranch != "main" || second.TargetBranchSource != "explicit" {
		t.Fatalf("явная ветка %+v", second)
	}
	saved, ok = store.snapshot(uuid.MustParse(second.ServiceID))
	if !ok || saved.TargetBranch != "main" || saved.TargetBranchSource != "explicit" {
		t.Fatalf("запись %+v", saved)
	}
	spaces := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant.String()+"/services",
		`{"name":"ledger","repo_url":"https://github.com/example/ledger","target_branch":"  "}`)
	if spaces.Code != http.StatusBadRequest {
		t.Fatalf("пробелы %d %s", spaces.Code, spaces.Body.Bytes())
	}
	assertField(t, spaces.Body.Bytes(), "target_branch")
}

func TestACCore031ListPage(t *testing.T) {
	store := newMem()
	tenant := uuid.New()
	store.addTenant(tenant)
	handler := mountCatalog(catalog.NewService(store))
	empty := request(handler, http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/services", "")
	if empty.Code != http.StatusOK {
		t.Fatalf("пустой список %d %s", empty.Code, empty.Body.Bytes())
	}
	assertPage(t, empty.Body.Bytes(), nil, "")
	ids := make([]string, 0, 250)
	for i := 0; i < 250; i++ {
		body := `{"name":"s` + pad3(i) + `","repo_url":"https://github.com/example/s` + pad3(i) + `"}`
		rec := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant.String()+"/services", body)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("создание %d: %d %s", i, rec.Code, rec.Body.Bytes())
		}
		ids = append(ids, decodeAccepted(t, rec.Body.Bytes()).ServiceID)
	}
	sort.Strings(ids)
	first := request(handler, http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/services?limit=100", "")
	if first.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", first.Code, first.Body.Bytes())
	}
	page := assertPage(t, first.Body.Bytes(), ids[:100], ids[99])
	if page[0].Staleness != "fresh" || page[0].LatestJobStatus == nil || *page[0].LatestJobStatus != "queued" {
		t.Fatalf("карточка %+v", page[0])
	}
	if page[0].LastDocumentedSHA != nil {
		t.Fatalf("sha %+v", page[0].LastDocumentedSHA)
	}
	plain := request(handler, http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/services", "")
	assertPage(t, plain.Body.Bytes(), ids[:100], ids[99])
	second := request(handler, http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/services?limit=100&cursor="+ids[99], "")
	if second.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", second.Code, second.Body.Bytes())
	}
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
	third := request(handler, http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/services?limit=100&cursor="+ids[199], "")
	assertPage(t, third.Body.Bytes(), ids[200:], "")
}

func TestACCore036AliasConflict(t *testing.T) {
	store := newMem()
	shop := uuid.New()
	ops := uuid.New()
	store.addTenant(shop)
	store.addTenant(ops)
	handler := mountCatalog(catalog.NewService(store))
	ok := request(handler, http.MethodPost, "/api/v1/tenants/"+shop.String()+"/services",
		`{"name":"checkout","repo_url":"https://github.com/example/checkout","aliases":["pay-api"]}`)
	if ok.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", ok.Code, ok.Body.Bytes())
	}
	checkout := decodeAccepted(t, ok.Body.Bytes())
	clash := request(handler, http.MethodPost, "/api/v1/tenants/"+shop.String()+"/services",
		`{"name":"billing","repo_url":"https://github.com/example/billing","aliases":["pay-api"]}`)
	if clash.Code != http.StatusConflict {
		t.Fatalf("код %d тело %s", clash.Code, clash.Body.Bytes())
	}
	assertFieldCode(t, clash.Body.Bytes(), "CONFLICT", "Алиас уже занят", "aliases")
	if store.live(shop) != 1 {
		t.Fatalf("вторая строка создана: %d", store.live(shop))
	}
	other := request(handler, http.MethodPost, "/api/v1/tenants/"+ops.String()+"/services",
		`{"name":"billing","repo_url":"https://github.com/example/billing","aliases":["pay-api"]}`)
	if other.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", other.Code, other.Body.Bytes())
	}
	opsAccepted := decodeAccepted(t, other.Body.Bytes())
	saved, okRow := store.snapshot(uuid.MustParse(opsAccepted.ServiceID))
	if !okRow || len(saved.Aliases) != 1 || saved.Aliases[0] != "pay-api" || saved.TenantID != ops {
		t.Fatalf("алиас ops %+v", saved)
	}
	again, okRow := store.snapshot(uuid.MustParse(checkout.ServiceID))
	if !okRow || len(again.Aliases) != 1 || again.Aliases[0] != "pay-api" {
		t.Fatalf("алиас shop %+v", again)
	}
	byName := request(handler, http.MethodPost, "/api/v1/tenants/"+shop.String()+"/services",
		`{"name":"inventory","repo_url":"https://github.com/example/inventory","aliases":["checkout"]}`)
	if byName.Code != http.StatusConflict {
		t.Fatalf("имя %d %s", byName.Code, byName.Body.Bytes())
	}
	assertFieldCode(t, byName.Body.Bytes(), "CONFLICT", "Алиас уже занят", "aliases")
	if store.live(shop) != 1 {
		t.Fatalf("сервис по имени чужого алиаса создан: %d", store.live(shop))
	}
	same := request(handler, http.MethodPost, "/api/v1/tenants/"+ops.String()+"/services",
		`{"name":"pay-api","repo_url":"https://github.com/example/pay"}`)
	if same.Code != http.StatusConflict {
		t.Fatalf("имя занято алиасом %d %s", same.Code, same.Body.Bytes())
	}
	assertErrorCode(t, same.Body.Bytes(), "CONFLICT", "Имя уже занято")
	if store.live(ops) != 1 {
		t.Fatalf("ops %d", store.live(ops))
	}
}

func TestACCore042RepoValidation(t *testing.T) {
	store := newMem()
	tenant := uuid.New()
	store.addTenant(tenant)
	svc := catalog.NewService(store)
	handler := mountCatalog(svc)
	cases := []struct {
		body  string
		field string
	}{
		{`{"name":"checkout","repo_url":"http://example.com/a"}`, "repo_url"},
		{`{"name":"checkout","repo_url":"https://github.com/example/checkout","repo_path":"../x"}`, "repo_path"},
		{`{"name":"checkout","repo_url":"https://github.com/example/checkout","repo_path":"./x"}`, "repo_path"},
		{`{"name":"checkout","repo_url":"https://github.com/example/../checkout"}`, "repo_url"},
		{`{"name":"checkout","repo_url":"file:///demo/a/../b"}`, "repo_url"},
	}
	for _, item := range cases {
		rec := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant.String()+"/services", item.body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("тело %s код %d ответ %s", item.body, rec.Code, rec.Body.Bytes())
		}
		assertField(t, rec.Body.Bytes(), item.field)
		if store.live(tenant) != 0 {
			t.Fatal("сервис записан")
		}
	}
	_, err := svc.CreateService(context.Background(), catalog.CreateInput{
		TenantID: tenant,
		Name:     "checkout",
		RepoURL:  "https://github.com/example/../checkout",
	})
	assertDomainField(t, err, "VALIDATION_ERROR", "repo_url")
	_, err = svc.CreateService(context.Background(), catalog.CreateInput{
		TenantID: tenant,
		Name:     "checkout",
		RepoURL:  "https://github.com/example/checkout",
		RepoPath: "../x",
	})
	assertDomainField(t, err, "VALIDATION_ERROR", "repo_path")
	if store.live(tenant) != 0 {
		t.Fatal("use case записал строку")
	}
	file := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant.String()+"/services",
		`{"name":"checkout","repo_url":"file:///demo/a-checkout"}`)
	if file.Code != http.StatusAccepted {
		t.Fatalf("file %d %s", file.Code, file.Body.Bytes())
	}
}

func TestACCore043DeleteTwice(t *testing.T) {
	store := newMem()
	tenant := uuid.New()
	store.addTenant(tenant)
	handler := mountCatalog(catalog.NewService(store))
	created := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant.String()+"/services",
		`{"name":"checkout","repo_url":"https://github.com/example/checkout","aliases":["pay-api"]}`)
	if created.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", created.Code, created.Body.Bytes())
	}
	id := decodeAccepted(t, created.Body.Bytes()).ServiceID
	missing := request(handler, http.MethodDelete, "/api/v1/ops/services/"+uuid.NewString(), "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("чужой %d %s", missing.Code, missing.Body.Bytes())
	}
	assertErrorCode(t, missing.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	removed := request(handler, http.MethodDelete, "/api/v1/ops/services/"+id, "")
	if removed.Code != http.StatusNoContent || removed.Body.Len() != 0 {
		t.Fatalf("код %d тело %s", removed.Code, removed.Body.Bytes())
	}
	if store.live(tenant) != 0 {
		t.Fatal("сервис остался в списке")
	}
	list := request(handler, http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/services", "")
	assertPage(t, list.Body.Bytes(), nil, "")
	repeat := request(handler, http.MethodDelete, "/api/v1/ops/services/"+id, "")
	if repeat.Code != http.StatusNotFound {
		t.Fatalf("повтор %d %s", repeat.Code, repeat.Body.Bytes())
	}
	assertErrorCode(t, repeat.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	reused := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant.String()+"/services",
		`{"name":"billing","repo_url":"https://github.com/example/billing","aliases":["pay-api"]}`)
	if reused.Code != http.StatusAccepted {
		t.Fatalf("повтор алиаса %d %s", reused.Code, reused.Body.Bytes())
	}
}

func TestOwnNameIsNotStoredAsAlias(t *testing.T) {
	store := newMem()
	tenant := uuid.New()
	store.addTenant(tenant)
	handler := mountCatalog(catalog.NewService(store))
	rec := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant.String()+"/services",
		`{"name":"checkout","repo_url":"https://github.com/example/checkout","aliases":["checkout","pay-api"]}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	saved, ok := store.snapshot(uuid.MustParse(decodeAccepted(t, rec.Body.Bytes()).ServiceID))
	if !ok || len(saved.Aliases) != 1 || saved.Aliases[0] != "pay-api" {
		t.Fatalf("алиасы %+v", saved.Aliases)
	}
}

func TestDuplicateManualRejected(t *testing.T) {
	store := newMem()
	tenant := uuid.New()
	store.addTenant(tenant)
	handler := mountCatalog(catalog.NewService(store))
	path := "/api/v1/tenants/" + tenant.String() + "/services"
	env := request(handler, http.MethodPost, path, `{
		"name":"checkout","repo_url":"https://github.com/example/checkout",
		"key_env":[{"name":"CHECKOUT_URL"},{"name":"CHECKOUT_URL"}]
	}`)
	if env.Code != http.StatusBadRequest {
		t.Fatalf("env %d %s", env.Code, env.Body.Bytes())
	}
	assertField(t, env.Body.Bytes(), "key_env")
	logs := request(handler, http.MethodPost, path, `{
		"name":"checkout","repo_url":"https://github.com/example/checkout",
		"log_groups":[{"system":"loki","selector":"app"},{"system":"loki","selector":"app"}]
	}`)
	if logs.Code != http.StatusBadRequest {
		t.Fatalf("логи %d %s", logs.Code, logs.Body.Bytes())
	}
	assertField(t, logs.Body.Bytes(), "log_groups")
	links := request(handler, http.MethodPost, path, `{
		"name":"checkout","repo_url":"https://github.com/example/checkout",
		"links":[
			{"title":"a","url":"https://example.com/a","kind":"repo"},
			{"title":"b","url":"https://example.com/a","kind":"other"}
		]
	}`)
	if links.Code != http.StatusBadRequest {
		t.Fatalf("ссылки %d %s", links.Code, links.Body.Bytes())
	}
	assertField(t, links.Body.Bytes(), "links")
	if store.live(tenant) != 0 {
		t.Fatal("дубль записан")
	}
}

func TestUnknownTenant(t *testing.T) {
	handler := mountCatalog(catalog.NewService(newMem()))
	id := uuid.NewString()
	rec := request(handler, http.MethodPost, "/api/v1/tenants/"+id+"/services",
		`{"name":"checkout","repo_url":"https://github.com/example/checkout"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertErrorCode(t, rec.Body.Bytes(), "TENANT_NOT_FOUND", "Тенант не найден")
	list := request(handler, http.MethodGet, "/api/v1/tenants/"+id+"/services", "")
	if list.Code != http.StatusNotFound {
		t.Fatalf("список %d %s", list.Code, list.Body.Bytes())
	}
	assertErrorCode(t, list.Body.Bytes(), "TENANT_NOT_FOUND", "Тенант не найден")
}

func assertInitOutbox(t *testing.T, saved catalog.Record, accepted acceptedBody, tenant uuid.UUID, trace string) {
	t.Helper()
	if saved.Broker.Exchange != "daas.jobs" || saved.Broker.RoutingKey != "job.init" || saved.Broker.State != "pending" || saved.Broker.SSEEvent != "" {
		t.Fatalf("брокер %+v", saved.Broker)
	}
	if saved.SSE.SSEEvent != "job.queued" || saved.SSE.State != "published" || saved.SSE.Exchange != "" || saved.SSE.RoutingKey != "" {
		t.Fatalf("sse %+v", saved.SSE)
	}
	var payload struct {
		JobID     string `json:"job_id"`
		ServiceID string `json:"service_id"`
		TenantID  string `json:"tenant_id"`
		Kind      string `json:"kind"`
		Attempt   int    `json:"attempt"`
		TraceID   string `json:"trace_id"`
	}
	dec := json.NewDecoder(bytes.NewReader(saved.Broker.Payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload.JobID != accepted.JobID || payload.ServiceID != accepted.ServiceID || payload.TenantID != tenant.String() ||
		payload.Kind != "init" || payload.Attempt != 1 || payload.TraceID != trace {
		t.Fatalf("payload %+v", payload)
	}
	var sse struct {
		JobID string `json:"job_id"`
		Kind  string `json:"kind"`
	}
	sseDec := json.NewDecoder(bytes.NewReader(saved.SSE.Payload))
	sseDec.DisallowUnknownFields()
	if err := sseDec.Decode(&sse); err != nil {
		t.Fatal(err)
	}
	if sse.JobID != accepted.JobID || sse.Kind != "init" {
		t.Fatalf("sse payload %+v", sse)
	}
}

type acceptedBody struct {
	ServiceID          string `json:"service_id"`
	JobID              string `json:"job_id"`
	TargetBranch       string `json:"target_branch"`
	TargetBranchSource string `json:"target_branch_source"`
	Status             string `json:"status"`
}

type serviceItem struct {
	ID                 string  `json:"id"`
	TenantID           string  `json:"tenant_id"`
	Name               string  `json:"name"`
	RepoURL            string  `json:"repo_url"`
	RepoPath           string  `json:"repo_path"`
	TargetBranch       string  `json:"target_branch"`
	TargetBranchSource string  `json:"target_branch_source"`
	Staleness          string  `json:"staleness"`
	LastDocumentedSHA  *string `json:"last_documented_sha"`
	LatestJobStatus    *string `json:"latest_job_status"`
}

func decodeAccepted(t *testing.T, raw []byte) acceptedBody {
	t.Helper()
	var body acceptedBody
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		t.Fatalf("ответ %s: %v", raw, err)
	}
	if _, err := uuid.Parse(body.ServiceID); err != nil {
		t.Fatalf("service_id %q", body.ServiceID)
	}
	if _, err := uuid.Parse(body.JobID); err != nil {
		t.Fatalf("job_id %q", body.JobID)
	}
	return body
}

func assertPage(t *testing.T, raw []byte, want []string, cursor string) []serviceItem {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var body struct {
		Items []serviceItem `json:"items"`
		Next  *string       `json:"next_cursor"`
	}
	if err := dec.Decode(&body); err != nil {
		t.Fatalf("страница %s: %v", raw, err)
	}
	if body.Items == nil {
		t.Fatalf("items null %s", raw)
	}
	if len(body.Items) != len(want) {
		t.Fatalf("длина %d, ждали %d", len(body.Items), len(want))
	}
	for i, item := range body.Items {
		if item.ID != want[i] {
			t.Fatalf("позиция %d: %s != %s", i, item.ID, want[i])
		}
	}
	if cursor == "" {
		if body.Next != nil {
			t.Fatalf("cursor %q", *body.Next)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(raw, &top); err != nil {
			t.Fatal(err)
		}
		if string(bytes.TrimSpace(top["next_cursor"])) != "null" {
			t.Fatalf("next_cursor %s", top["next_cursor"])
		}
		return body.Items
	}
	if body.Next == nil || *body.Next != cursor {
		t.Fatalf("cursor %+v, ждали %s", body.Next, cursor)
	}
	return body.Items
}

func assertField(t *testing.T, raw []byte, field string) {
	t.Helper()
	assertFieldCode(t, raw, "VALIDATION_ERROR", "Поле "+field+" заполнено неверно", field)
}

func assertFieldCode(t *testing.T, raw []byte, code, message, field string) {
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
	if body.Error.Code != code || body.Error.Message != message || body.Error.Details["field"] != field {
		t.Fatalf("тело %s", raw)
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

func assertDomainField(t *testing.T, err error, code, field string) {
	t.Helper()
	var domain *httpx.Error
	if err == nil || !errors.As(err, &domain) || domain.Code != code || domain.Details["field"] != field {
		t.Fatalf("err %v", err)
	}
}

func mountCatalog(svc catalog.UseCase) http.Handler {
	return httpx.New(httpx.Deps{
		Mount: func(mux *http.ServeMux) {
			catalog.Mount(mux, svc)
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

func pad3(n int) string {
	text := strings.Repeat("0", 3) + itoa(n)
	return text[len(text)-3:]
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

type memStore struct {
	tenants    map[uuid.UUID]struct{}
	tenantName map[uuid.UUID]string
	rows       map[uuid.UUID]catalog.Record
	dead       map[uuid.UUID]struct{}
	names      map[string]uuid.UUID
	aliases    map[string]uuid.UUID
	extra      map[uuid.UUID]memExtra
	hidden     string
}

type memExtra struct {
	Stack     []catalog.StackItem
	Databases []catalog.Database
	Brokers   []catalog.Broker
	Staleness string
	Reason    *string
	SHA       *string
}

func newMem() *memStore {
	return &memStore{
		tenants:    map[uuid.UUID]struct{}{},
		tenantName: map[uuid.UUID]string{},
		rows:       map[uuid.UUID]catalog.Record{},
		dead:       map[uuid.UUID]struct{}{},
		names:      map[string]uuid.UUID{},
		aliases:    map[string]uuid.UUID{},
		extra:      map[uuid.UUID]memExtra{},
	}
}

func (m *memStore) addTenant(id uuid.UUID) {
	m.tenants[id] = struct{}{}
}

func (m *memStore) nameTenant(id uuid.UUID, name string) {
	m.tenantName[id] = name
}

func (m *memStore) plant(secret string) {
	m.hidden = secret
}

func (m *memStore) seedAnalysis(id uuid.UUID, extra memExtra, logs []catalog.LogGroup, links []catalog.Link, envs []catalog.KeyEnv) {
	rec := m.rows[id]
	rec.LogGroups = append(rec.LogGroups, logs...)
	rec.Links = append(rec.Links, links...)
	rec.KeyEnv = append(rec.KeyEnv, envs...)
	m.rows[id] = rec
	m.extra[id] = extra
}

func (m *memStore) snapshot(id uuid.UUID) (catalog.Record, bool) {
	rec, ok := m.rows[id]
	if !ok {
		return catalog.Record{}, false
	}
	if _, gone := m.dead[id]; gone {
		return catalog.Record{}, false
	}
	return rec, true
}

func (m *memStore) live(tenant uuid.UUID) int {
	n := 0
	for id, rec := range m.rows {
		if rec.TenantID != tenant {
			continue
		}
		if _, gone := m.dead[id]; gone {
			continue
		}
		n++
	}
	return n
}

func (m *memStore) Create(_ context.Context, rec catalog.Record) error {
	if _, ok := m.tenants[rec.TenantID]; !ok {
		return catalog.ErrTenantNotFound
	}
	if _, ok := m.names[pair(rec.TenantID, rec.Name)]; ok {
		return catalog.ErrNameConflict
	}
	if _, ok := m.aliases[pair(rec.TenantID, rec.Name)]; ok {
		return catalog.ErrNameConflict
	}
	for _, alias := range rec.Aliases {
		if _, ok := m.names[pair(rec.TenantID, alias)]; ok {
			return catalog.ErrAliasConflict
		}
		if _, ok := m.aliases[pair(rec.TenantID, alias)]; ok {
			return catalog.ErrAliasConflict
		}
	}
	m.rows[rec.ID] = rec
	m.names[pair(rec.TenantID, rec.Name)] = rec.ID
	for _, alias := range rec.Aliases {
		m.aliases[pair(rec.TenantID, alias)] = rec.ID
	}
	return nil
}

func (m *memStore) List(_ context.Context, tenantID uuid.UUID, limit int, cursor *uuid.UUID) (catalog.Page, error) {
	if _, ok := m.tenants[tenantID]; !ok {
		return catalog.Page{}, catalog.ErrTenantNotFound
	}
	items := make([]catalog.Service, 0)
	for id, rec := range m.rows {
		if rec.TenantID != tenantID {
			continue
		}
		if _, gone := m.dead[id]; gone {
			continue
		}
		if cursor != nil && rec.ID.String() <= cursor.String() {
			continue
		}
		status := rec.Job.Status
		items = append(items, catalog.Service{
			ID:                 rec.ID,
			TenantID:           rec.TenantID,
			Name:               rec.Name,
			RepoURL:            rec.RepoURL,
			RepoPath:           rec.RepoPath,
			TargetBranch:       rec.TargetBranch,
			TargetBranchSource: rec.TargetBranchSource,
			Staleness:          "fresh",
			LatestJobStatus:    &status,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].ID.String() < items[j].ID.String()
	})
	page := catalog.Page{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[len(page.Items)-1].ID
		page.NextCursor = &last
	}
	return page, nil
}

func (m *memStore) Delete(_ context.Context, id uuid.UUID, _ string) error {
	rec, ok := m.rows[id]
	if !ok {
		return catalog.ErrServiceNotFound
	}
	if _, gone := m.dead[id]; gone {
		return catalog.ErrServiceNotFound
	}
	m.dead[id] = struct{}{}
	delete(m.names, pair(rec.TenantID, rec.Name))
	for _, alias := range rec.Aliases {
		delete(m.aliases, pair(rec.TenantID, alias))
	}
	return nil
}

func pair(tenant uuid.UUID, name string) string {
	return tenant.String() + "/" + name
}
