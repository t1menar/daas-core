package catalog_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/catalog"
)

func TestACCore012PassportManualAndAuto(t *testing.T) {
	store := newMem()
	shop := uuid.New()
	payments := uuid.New()
	store.addTenant(shop)
	store.addTenant(payments)
	store.nameTenant(shop, "shop")
	store.nameTenant(payments, "payments")
	store.plant("fp-s3cr3t")
	t.Setenv("PASSPORT_CANARY", "passport-env-canary-77")
	handler := mountCatalog(catalog.NewService(store))

	checkout := createCheckout(t, handler, shop.String())
	store.seedAnalysis(uuid.MustParse(checkout.ServiceID), memExtra{
		Stack:     []catalog.StackItem{{Name: "go", Version: "1.23"}},
		Databases: []catalog.Database{{Engine: "postgresql", Name: "checkout", Description: "Заказы"}},
		Brokers:   []catalog.Broker{{Kind: "topic", Name: "stock.reserved", Description: "Резерв"}},
		Staleness: "fresh",
	}, []catalog.LogGroup{
		{Source: catalog.OriginAuto, System: "elk", Selector: "app=auto", Description: "авто"},
	}, []catalog.Link{
		{Source: catalog.OriginAuto, Title: "Репозиторий", URL: "https://github.com/example/checkout", Kind: "repo"},
	}, []catalog.KeyEnv{
		{Source: catalog.OriginAuto, Name: "API_TOKEN", Description: "секрет, значение не сохраняется"},
	})
	foreign := request(handler, http.MethodPost, "/api/v1/tenants/"+payments.String()+"/services", `{
		"name":"billing",
		"repo_url":"https://github.com/example/billing",
		"links":[{"title":"Чужой","url":"https://payments.example/only","kind":"other"}],
		"key_env":[{"name":"PAY_SECRET","description":"секрет, значение не сохраняется"}]
	}`)
	if foreign.Code != http.StatusAccepted {
		t.Fatalf("чужой сервис %d %s", foreign.Code, foreign.Body.Bytes())
	}
	billing := decodeAccepted(t, foreign.Body.Bytes())

	rec := request(handler, http.MethodGet, "/api/v1/services/"+checkout.ServiceID+"/passport", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	if rec.Header().Get("X-Trace-Id") == "" {
		t.Fatal("нет trace")
	}
	body := decodePassport(t, rec.Body.Bytes())
	if body.ServiceID != checkout.ServiceID || body.Name != "checkout" || body.TenantID != shop.String() || body.TenantName != "shop" {
		t.Fatalf("шапка %+v", body)
	}
	if body.Team != "shop" || body.Description != "Оформление заказа" || body.RepoURL != "https://github.com/example/checkout" {
		t.Fatalf("сервис %+v", body)
	}
	if body.RepoPath != "" || body.TargetBranch != "" || body.TargetBranchSource != "default" || body.Staleness != "fresh" {
		t.Fatalf("ветка %+v", body)
	}
	if body.StalenessReason != nil || body.LastDocumentedSHA != nil {
		t.Fatalf("пустые поля %+v %+v", body.StalenessReason, body.LastDocumentedSHA)
	}
	if len(body.Aliases) != 2 || body.Aliases[0] != "checkout-svc" || body.Aliases[1] != "pay-api" {
		t.Fatalf("алиасы %+v", body.Aliases)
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
	if body.LogGroups[0].Source != "manual" || body.Links[0].Source != "manual" || body.KeyEnv[0].Source != "manual" {
		t.Fatalf("manual должен идти раньше auto: %+v", body)
	}
	assertNoSecrets(t, rec.Body.Bytes(), "fp-s3cr3t", "passport-env-canary-77", "https://payments.example/only", "PAY_SECRET", "sample-token")

	other := request(handler, http.MethodGet, "/api/v1/services/"+billing.ServiceID+"/passport", "")
	if other.Code != http.StatusOK {
		t.Fatalf("чужой паспорт %d %s", other.Code, other.Body.Bytes())
	}
	otherBody := decodePassport(t, other.Body.Bytes())
	if otherBody.TenantName != "payments" || otherBody.TenantID != payments.String() {
		t.Fatalf("тенант %+v", otherBody)
	}
	assertNoSecrets(t, other.Body.Bytes(), "https://wiki.example/checkout", "CHECKOUT_URL", "app=checkout", "fp-s3cr3t")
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

	removed := request(handler, http.MethodDelete, "/api/v1/ops/services/"+checkout.ServiceID, "")
	if removed.Code != http.StatusNoContent {
		t.Fatalf("удаление %d %s", removed.Code, removed.Body.Bytes())
	}
	gone := request(handler, http.MethodGet, "/api/v1/services/"+checkout.ServiceID+"/passport", "")
	if gone.Code != http.StatusNotFound {
		t.Fatalf("удалённый %d %s", gone.Code, gone.Body.Bytes())
	}
	assertErrorCode(t, gone.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	still := request(handler, http.MethodGet, "/api/v1/services/"+billing.ServiceID+"/passport", "")
	if still.Code != http.StatusOK {
		t.Fatalf("чужой после удаления %d %s", still.Code, still.Body.Bytes())
	}
	if os.Getenv("PASSPORT_CANARY") != "passport-env-canary-77" {
		t.Fatal("тест стёр canary")
	}
}

func TestACCore040PatchLogGroups(t *testing.T) {
	store := newMem()
	shop := uuid.New()
	other := uuid.New()
	store.addTenant(shop)
	store.addTenant(other)
	store.nameTenant(shop, "shop")
	store.nameTenant(other, "ops")
	handler := mountCatalog(catalog.NewService(store))
	checkout := createCheckout(t, handler, shop.String())
	id := uuid.MustParse(checkout.ServiceID)
	store.seedAnalysis(id, memExtra{Staleness: "fresh"}, []catalog.LogGroup{
		{Source: catalog.OriginAuto, System: "elk", Selector: "app=auto", Description: "авто"},
	}, []catalog.Link{
		{Source: catalog.OriginAuto, Title: "Репозиторий", URL: "https://github.com/example/checkout", Kind: "repo"},
	}, []catalog.KeyEnv{
		{Source: catalog.OriginAuto, Name: "API_TOKEN", Description: "секрет, значение не сохраняется"},
	})
	before, ok := store.snapshot(id)
	if !ok {
		t.Fatal("нет записи")
	}
	jobsBefore := before.Job.ID

	raw := `{
		"log_groups":[{"system":"manual","selector":"app=new","description":"новая группа"}],
		"target_branch":"develop"
	}`
	rec := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, raw)
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	body := decodePassport(t, rec.Body.Bytes())
	if body.TargetBranch != "develop" || body.TargetBranchSource != "explicit" {
		t.Fatalf("ветка %+v", body)
	}
	if len(body.LogGroups) != 2 {
		t.Fatalf("группы %+v", body.LogGroups)
	}
	assertLog(t, body, "manual", "manual", "app=new", "новая группа")
	assertLog(t, body, "auto", "elk", "app=auto", "авто")
	if hasLog(body, "app=checkout") {
		t.Fatal("старая manual-группа осталась")
	}
	assertLink(t, body, "manual", "readme", "Вики", "https://wiki.example/checkout")
	assertLink(t, body, "auto", "repo", "Репозиторий", "https://github.com/example/checkout")
	assertEnv(t, body, "manual", "CHECKOUT_URL", "адрес витрины")
	assertEnv(t, body, "auto", "API_TOKEN", "секрет, значение не сохраняется")
	if body.Team != "shop" || len(body.Aliases) != 2 {
		t.Fatalf("чужие поля %+v", body)
	}
	saved, ok := store.snapshot(id)
	if !ok || saved.Job.ID != jobsBefore || saved.TargetBranch != "develop" || saved.TargetBranchSource != "explicit" {
		t.Fatalf("job или ветка изменились не так: %+v", saved.Job)
	}

	same := request(handler, http.MethodGet, "/api/v1/services/"+checkout.ServiceID+"/passport", "")
	if same.Code != http.StatusOK || string(same.Body.Bytes()) != string(rec.Body.Bytes()) {
		t.Fatalf("GET отличается от PATCH: %s vs %s", same.Body.Bytes(), rec.Body.Bytes())
	}

	teamOnly := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{"team":"payments"}`)
	if teamOnly.Code != http.StatusOK {
		t.Fatalf("team %d %s", teamOnly.Code, teamOnly.Body.Bytes())
	}
	teamBody := decodePassport(t, teamOnly.Body.Bytes())
	if teamBody.Team != "payments" || teamBody.TargetBranch != "develop" || teamBody.TargetBranchSource != "explicit" {
		t.Fatalf("team не изолирован %+v", teamBody)
	}
	assertLog(t, teamBody, "manual", "manual", "app=new", "новая группа")
	assertLog(t, teamBody, "auto", "elk", "app=auto", "авто")

	cleared := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{"log_groups":[]}`)
	if cleared.Code != http.StatusOK {
		t.Fatalf("пусто %d %s", cleared.Code, cleared.Body.Bytes())
	}
	clearBody := decodePassport(t, cleared.Body.Bytes())
	if len(clearBody.LogGroups) != 1 {
		t.Fatalf("группы %+v", clearBody.LogGroups)
	}
	assertLog(t, clearBody, "auto", "elk", "app=auto", "авто")
	if clearBody.TargetBranch != "develop" {
		t.Fatalf("ветка сброшена %+v", clearBody.TargetBranch)
	}

	links := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{
		"links":[{"title":"Сваггер","url":"https://wiki.example/swagger","kind":"swagger"}]
	}`)
	if links.Code != http.StatusOK {
		t.Fatalf("links %d %s", links.Code, links.Body.Bytes())
	}
	linkBody := decodePassport(t, links.Body.Bytes())
	if len(linkBody.Links) != 2 {
		t.Fatalf("ссылки %+v", linkBody.Links)
	}
	assertLink(t, linkBody, "manual", "swagger", "Сваггер", "https://wiki.example/swagger")
	assertLink(t, linkBody, "auto", "repo", "Репозиторий", "https://github.com/example/checkout")
	if hasLink(linkBody, "https://wiki.example/checkout") {
		t.Fatal("старая manual-ссылка осталась")
	}

	envs := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{
		"key_env":[{"name":"NEW_FLAG","description":"флаг"}]
	}`)
	if envs.Code != http.StatusOK {
		t.Fatalf("env %d %s", envs.Code, envs.Body.Bytes())
	}
	envBody := decodePassport(t, envs.Body.Bytes())
	assertEnv(t, envBody, "manual", "NEW_FLAG", "флаг")
	assertEnv(t, envBody, "auto", "API_TOKEN", "секрет, значение не сохраняется")
	if hasEnv(envBody, "CHECKOUT_URL") {
		t.Fatal("старый manual env остался")
	}
	assertNoSecrets(t, envs.Body.Bytes(), "fp-s3cr3t", "passport-env-canary-77")

	clash := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{
		"key_env":[{"name":"API_TOKEN","description":"нельзя затереть auto"}]
	}`)
	if clash.Code != http.StatusBadRequest {
		t.Fatalf("конфликт env %d %s", clash.Code, clash.Body.Bytes())
	}
	assertField(t, clash.Body.Bytes(), "key_env")
	afterClash := decodePassport(t, request(handler, http.MethodGet, "/api/v1/services/"+checkout.ServiceID+"/passport", "").Body.Bytes())
	assertEnv(t, afterClash, "manual", "NEW_FLAG", "флаг")
	assertEnv(t, afterClash, "auto", "API_TOKEN", "секрет, значение не сохраняется")

	neighbor := request(handler, http.MethodPost, "/api/v1/tenants/"+shop.String()+"/services",
		`{"name":"billing","repo_url":"https://github.com/example/billing","aliases":["taken"]}`)
	if neighbor.Code != http.StatusAccepted {
		t.Fatalf("сосед %d %s", neighbor.Code, neighbor.Body.Bytes())
	}
	aliasClash := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{"aliases":["taken"]}`)
	if aliasClash.Code != http.StatusConflict {
		t.Fatalf("алиас %d %s", aliasClash.Code, aliasClash.Body.Bytes())
	}
	assertFieldCode(t, aliasClash.Body.Bytes(), "CONFLICT", "Алиас уже занят", "aliases")
	kept := decodePassport(t, request(handler, http.MethodGet, "/api/v1/services/"+checkout.ServiceID+"/passport", "").Body.Bytes())
	if len(kept.Aliases) != 2 || kept.Aliases[0] != "checkout-svc" || kept.Aliases[1] != "pay-api" {
		t.Fatalf("алиасы откатились не так %+v", kept.Aliases)
	}

	outside := request(handler, http.MethodPost, "/api/v1/tenants/"+other.String()+"/services",
		`{"name":"inventory","repo_url":"https://github.com/example/inventory","aliases":["outside"]}`)
	if outside.Code != http.StatusAccepted {
		t.Fatalf("чужой алиас %d %s", outside.Code, outside.Body.Bytes())
	}
	renamed := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{"aliases":["checkout","outside"]}`)
	if renamed.Code != http.StatusOK {
		t.Fatalf("замена алиасов %d %s", renamed.Code, renamed.Body.Bytes())
	}
	renamedBody := decodePassport(t, renamed.Body.Bytes())
	if len(renamedBody.Aliases) != 1 || renamedBody.Aliases[0] != "outside" {
		t.Fatalf("алиасы %+v", renamedBody.Aliases)
	}

	dupLog := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{
		"log_groups":[{"system":"loki","selector":"app=x","description":"а"},{"system":"loki","selector":"app=x","description":"б"}]
	}`)
	if dupLog.Code != http.StatusBadRequest {
		t.Fatalf("дубль логов %d %s", dupLog.Code, dupLog.Body.Bytes())
	}
	assertField(t, dupLog.Body.Bytes(), "log_groups")
	dupLink := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{
		"links":[{"title":"А","url":"https://wiki.example/same","kind":"other"},{"title":"Б","url":"https://wiki.example/same","kind":"readme"}]
	}`)
	if dupLink.Code != http.StatusBadRequest {
		t.Fatalf("дубль ссылок %d %s", dupLink.Code, dupLink.Body.Bytes())
	}
	assertField(t, dupLink.Body.Bytes(), "links")
	dupEnv := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{
		"key_env":[{"name":"NEW_FLAG","description":"а"},{"name":"NEW_FLAG","description":"б"}]
	}`)
	if dupEnv.Code != http.StatusBadRequest {
		t.Fatalf("дубль env %d %s", dupEnv.Code, dupEnv.Body.Bytes())
	}
	assertField(t, dupEnv.Body.Bytes(), "key_env")
	badBranch := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{"target_branch":"bad branch"}`)
	if badBranch.Code != http.StatusBadRequest {
		t.Fatalf("ветка %d %s", badBranch.Code, badBranch.Body.Bytes())
	}
	assertField(t, badBranch.Body.Bytes(), "target_branch")
	blankBranch := request(handler, http.MethodPatch, "/api/v1/ops/services/"+checkout.ServiceID, `{"target_branch":" "}`)
	if blankBranch.Code != http.StatusBadRequest {
		t.Fatalf("пробел %d %s", blankBranch.Code, blankBranch.Body.Bytes())
	}
	assertFieldCode(t, blankBranch.Body.Bytes(), "VALIDATION_ERROR", "Поле target_branch обязательно", "target_branch")

	unknown := request(handler, http.MethodPatch, "/api/v1/ops/services/"+uuid.NewString(), `{"team":"x"}`)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("нет сервиса %d %s", unknown.Code, unknown.Body.Bytes())
	}
	assertErrorCode(t, unknown.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	badID := request(handler, http.MethodPatch, "/api/v1/ops/services/not-a-uuid", `{"team":"x"}`)
	if badID.Code != http.StatusBadRequest {
		t.Fatalf("uuid %d %s", badID.Code, badID.Body.Bytes())
	}
	assertField(t, badID.Body.Bytes(), "serviceId")
}

func createCheckout(t *testing.T, handler http.Handler, tenant string) acceptedBody {
	t.Helper()
	body := `{
		"name":"checkout",
		"repo_url":"https://github.com/example/checkout",
		"team":"shop",
		"description":"Оформление заказа",
		"aliases":["pay-api","checkout-svc","checkout"],
		"log_groups":[{"system":"loki","selector":"app=checkout","description":"логи оформления"}],
		"links":[{"title":"Вики","url":"https://wiki.example/checkout","kind":"readme"}],
		"key_env":[{"name":"CHECKOUT_URL","description":"адрес витрины"}]
	}`
	rec := request(handler, http.MethodPost, "/api/v1/tenants/"+tenant+"/services", body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("создание %d %s", rec.Code, rec.Body.Bytes())
	}
	return decodeAccepted(t, rec.Body.Bytes())
}

type passportBody struct {
	ServiceID          string         `json:"service_id"`
	Name               string         `json:"name"`
	Aliases            []string       `json:"aliases"`
	TenantID           string         `json:"tenant_id"`
	TenantName         string         `json:"tenant_name"`
	Team               string         `json:"team"`
	Description        string         `json:"description"`
	Stack              []namedVersion `json:"stack"`
	RepoURL            string         `json:"repo_url"`
	TargetBranch       string         `json:"target_branch"`
	TargetBranchSource string         `json:"target_branch_source"`
	RepoPath           string         `json:"repo_path"`
	Databases          []namedText    `json:"databases"`
	Brokers            []namedText    `json:"brokers"`
	LogGroups          []logItem      `json:"log_groups"`
	KeyEnv             []envItem      `json:"key_env"`
	Links              []linkItem     `json:"links"`
	Staleness          string         `json:"staleness"`
	StalenessReason    *string        `json:"staleness_reason"`
	LastDocumentedSHA  *string        `json:"last_documented_sha"`
}

type namedVersion struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type namedText struct {
	Engine      string `json:"engine"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type logItem struct {
	System      string `json:"system"`
	Selector    string `json:"selector"`
	Description string `json:"description"`
	Source      string `json:"source"`
}

type envItem struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"`
}

type linkItem struct {
	Title  string `json:"title"`
	URL    string `json:"url"`
	Kind   string `json:"kind"`
	Source string `json:"source"`
}

func decodePassport(t *testing.T, raw []byte) passportBody {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var body passportBody
	if err := dec.Decode(&body); err != nil {
		t.Fatalf("паспорт %s: %v", raw, err)
	}
	if body.Aliases == nil || body.Stack == nil || body.Databases == nil || body.Brokers == nil || body.LogGroups == nil || body.KeyEnv == nil || body.Links == nil {
		t.Fatalf("список null %s", raw)
	}
	return body
}

func assertLink(t *testing.T, body passportBody, source, kind, title, url string) {
	t.Helper()
	for _, item := range body.Links {
		if item.Source == source && item.Kind == kind && item.Title == title && item.URL == url {
			return
		}
	}
	t.Fatalf("нет ссылки %s %s %s %s в %+v", source, kind, title, url, body.Links)
}

func assertLog(t *testing.T, body passportBody, source, system, selector, description string) {
	t.Helper()
	for _, item := range body.LogGroups {
		if item.Source == source && item.System == system && item.Selector == selector && item.Description == description {
			return
		}
	}
	t.Fatalf("нет группы %s %s %s в %+v", source, system, selector, body.LogGroups)
}

func assertEnv(t *testing.T, body passportBody, source, name, description string) {
	t.Helper()
	for _, item := range body.KeyEnv {
		if item.Source == source && item.Name == name && item.Description == description {
			return
		}
	}
	t.Fatalf("нет env %s %s в %+v", source, name, body.KeyEnv)
}

func hasLog(body passportBody, selector string) bool {
	for _, item := range body.LogGroups {
		if item.Selector == selector {
			return true
		}
	}
	return false
}

func hasLink(body passportBody, url string) bool {
	for _, item := range body.Links {
		if item.URL == url {
			return true
		}
	}
	return false
}

func hasEnv(body passportBody, name string) bool {
	for _, item := range body.KeyEnv {
		if item.Name == name {
			return true
		}
	}
	return false
}

func assertNoSecrets(t *testing.T, raw []byte, banned ...string) {
	t.Helper()
	text := string(raw)
	for _, item := range banned {
		if item != "" && strings.Contains(text, item) {
			t.Fatalf("в ответе есть %q: %s", item, text)
		}
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	walkSecretKeys(t, parsed)
}

func (m *memStore) Passport(_ context.Context, id uuid.UUID) (catalog.Passport, error) {
	rec, ok := m.rows[id]
	if !ok {
		return catalog.Passport{}, catalog.ErrServiceNotFound
	}
	if _, gone := m.dead[id]; gone {
		return catalog.Passport{}, catalog.ErrServiceNotFound
	}
	if _, ok := m.tenants[rec.TenantID]; !ok {
		return catalog.Passport{}, catalog.ErrServiceNotFound
	}
	extra := m.extra[id]
	stale := extra.Staleness
	if stale == "" {
		stale = "fresh"
	}
	return catalog.Passport{
		ServiceID:          rec.ID,
		Name:               rec.Name,
		Aliases:            append([]string{}, rec.Aliases...),
		TenantID:           rec.TenantID,
		TenantName:         m.tenantName[rec.TenantID],
		Team:               rec.Team,
		Description:        rec.Description,
		Stack:              append([]catalog.StackItem{}, extra.Stack...),
		RepoURL:            rec.RepoURL,
		RepoPath:           rec.RepoPath,
		TargetBranch:       rec.TargetBranch,
		TargetBranchSource: rec.TargetBranchSource,
		Databases:          append([]catalog.Database{}, extra.Databases...),
		Brokers:            append([]catalog.Broker{}, extra.Brokers...),
		LogGroups:          append([]catalog.LogGroup{}, rec.LogGroups...),
		KeyEnv:             append([]catalog.KeyEnv{}, rec.KeyEnv...),
		Links:              append([]catalog.Link{}, rec.Links...),
		Staleness:          stale,
		StalenessReason:    extra.Reason,
		LastDocumentedSHA:  extra.SHA,
	}, nil
}

func (m *memStore) Patch(ctx context.Context, id uuid.UUID, patch catalog.Patch) (catalog.Passport, error) {
	current, err := m.Passport(ctx, id)
	if err != nil {
		return catalog.Passport{}, err
	}
	next, err := catalog.MergePatch(current, patch)
	if err != nil {
		return catalog.Passport{}, err
	}
	if patch.Aliases != nil {
		if err := m.aliasClash(next.TenantID, id, next.Aliases); err != nil {
			return catalog.Passport{}, err
		}
	}
	rec := m.rows[id]
	rec.Team = next.Team
	rec.Description = next.Description
	rec.TargetBranch = next.TargetBranch
	rec.TargetBranchSource = next.TargetBranchSource
	rec.Aliases = append([]string{}, next.Aliases...)
	rec.LogGroups = append([]catalog.LogGroup{}, next.LogGroups...)
	rec.Links = append([]catalog.Link{}, next.Links...)
	rec.KeyEnv = append([]catalog.KeyEnv{}, next.KeyEnv...)
	m.rows[id] = rec
	if patch.Aliases != nil {
		m.rewireAliases(rec)
	}
	return m.Passport(ctx, id)
}

func (m *memStore) aliasClash(tenant, self uuid.UUID, aliases []string) error {
	for _, alias := range aliases {
		if owner, ok := m.names[pair(tenant, alias)]; ok && owner != self {
			return catalog.ErrAliasConflict
		}
		if owner, ok := m.aliases[pair(tenant, alias)]; ok && owner != self {
			return catalog.ErrAliasConflict
		}
	}
	return nil
}

func (m *memStore) rewireAliases(rec catalog.Record) {
	for key, owner := range m.aliases {
		if owner == rec.ID {
			delete(m.aliases, key)
		}
	}
	for _, alias := range rec.Aliases {
		m.aliases[pair(rec.TenantID, alias)] = rec.ID
	}
}

func walkSecretKeys(t *testing.T, value any) {
	t.Helper()
	switch item := value.(type) {
	case map[string]any:
		for key, child := range item {
			switch strings.ToLower(key) {
			case "value", "secret", "token", "password", "ciphertext", "deploy_token", "deploy_token_ciphertext":
				t.Fatalf("ключ %s", key)
			}
			walkSecretKeys(t, child)
		}
	case []any:
		for _, child := range item {
			walkSecretKeys(t, child)
		}
	}
}
