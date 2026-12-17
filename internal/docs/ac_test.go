package docs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/docs"
	"github.com/t1menar/daas-core/internal/platform/httpx"
	"github.com/t1menar/daas-core/internal/platform/log"
)

const (
	currentBody = "текущий обзор"
	olderBody   = "старый обзор"
	tieBody     = "промежуточный обзор"
	foreignBody = "чужой обзор"
	secretBody  = "sample-token и v1:ciphertext-hidden"
)

var (
	newerAt = time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	olderAt = time.Date(2026, 1, 1, 8, 30, 0, 0, time.UTC)
	highID  = uuid.MustParse("ffffffff-ffff-4fff-bfff-ffffffffffff")
	lowID   = uuid.MustParse("00000000-0000-4000-8000-000000000010")
	oldID   = uuid.MustParse("11111111-1111-4111-8111-111111111111")
)

func TestACCore013CurrentBodyAndVersionsNewestFirst(t *testing.T) {
	store := newMem()
	shop := uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1")
	checkout := uuid.MustParse("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb1")
	store.add(shop, checkout, fixture(checkout))
	handler := mountDocs(docs.NewService(store))

	list := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections", "")
	if list.Code != http.StatusOK {
		t.Fatalf("оглавление %d %s", list.Code, list.Body.Bytes())
	}
	if list.Header().Get("X-Trace-Id") == "" {
		t.Fatal("нет trace у оглавления")
	}
	heads := decodeHeads(t, list.Body.Bytes())
	if len(heads) != 3 {
		t.Fatalf("оглавление %+v", heads)
	}
	wantOrder := []string{"overview", "setup", "api"}
	for i, slug := range wantOrder {
		if heads[i].Slug != slug {
			t.Fatalf("порядок %d: %+v", i, heads)
		}
	}
	if heads[0].Title != "Обзор" || heads[0].Position != 0 || heads[0].ParentSlug != nil {
		t.Fatalf("overview %+v", heads[0])
	}
	if heads[1].Title != "Установка" || heads[1].ParentSlug == nil || *heads[1].ParentSlug != "overview" || heads[1].Position != 0 {
		t.Fatalf("setup %+v", heads[1])
	}
	if bytes.Contains(list.Body.Bytes(), []byte("body_md")) || bytes.Contains(list.Body.Bytes(), []byte(currentBody)) || bytes.Contains(list.Body.Bytes(), []byte(olderBody)) {
		t.Fatalf("оглавление содержит тело %s", list.Body.Bytes())
	}

	got := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/overview", "")
	if got.Code != http.StatusOK {
		t.Fatalf("раздел %d %s", got.Code, got.Body.Bytes())
	}
	section := decodeSection(t, got.Body.Bytes())
	if section.Slug != "overview" || section.Title != "Обзор" || section.Position != 0 || section.ParentSlug != nil {
		t.Fatalf("шапка %+v", section)
	}
	if section.BodyMD != currentBody || section.BodyHash != strings.Repeat("a", 64) {
		t.Fatalf("тело %+v", section)
	}
	sha := "0123456789abcdef0123456789abcdef01234567"
	if section.CommitSHA == nil || *section.CommitSHA != sha {
		t.Fatalf("sha %+v", section.CommitSHA)
	}
	if len(section.SourceRefs) != 3 {
		t.Fatalf("ссылки %+v", section.SourceRefs)
	}
	if section.SourceRefs[0].Path != "a.go" || section.SourceRefs[0].StartLine != 1 || section.SourceRefs[0].EndLine != 2 {
		t.Fatalf("первая ссылка %+v", section.SourceRefs[0])
	}
	if section.SourceRefs[1].Path != "a.go" || section.SourceRefs[1].StartLine != 3 || section.SourceRefs[1].EndLine != 4 {
		t.Fatalf("вторая ссылка %+v", section.SourceRefs[1])
	}
	if section.SourceRefs[2].Path != "b.go" || section.SourceRefs[2].StartLine != 10 || section.SourceRefs[2].EndLine != 12 {
		t.Fatalf("третья ссылка %+v", section.SourceRefs[2])
	}
	assertKeys(t, got.Body.Bytes(), "slug", "title", "parent_slug", "position", "body_md", "body_hash", "commit_sha", "source_refs")

	versions := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/overview/versions", "")
	if versions.Code != http.StatusOK {
		t.Fatalf("версии %d %s", versions.Code, versions.Body.Bytes())
	}
	items := decodeVersions(t, versions.Body.Bytes())
	if len(items) != 3 {
		t.Fatalf("версии %+v", items)
	}
	if items[0].ID != highID.String() || items[0].BodyMD != currentBody || items[0].Source != "update" {
		t.Fatalf("новая %+v", items[0])
	}
	if items[1].ID != lowID.String() || items[1].BodyMD != tieBody || items[1].Source != "reanalyze" {
		t.Fatalf("равное время %+v", items[1])
	}
	if items[2].ID != oldID.String() || items[2].BodyMD != olderBody || items[2].Source != "init" {
		t.Fatalf("старая %+v", items[2])
	}
	assertTime(t, items[0].CreatedAt, newerAt)
	assertTime(t, items[1].CreatedAt, newerAt)
	assertTime(t, items[2].CreatedAt, olderAt)
	if items[0].CommitSHA == nil || *items[0].CommitSHA != sha || items[2].CommitSHA != nil {
		t.Fatalf("sha версий %+v %+v", items[0].CommitSHA, items[2].CommitSHA)
	}
	if items[0].Slug != "overview" || items[0].Title != "Обзор" {
		t.Fatalf("шапка версии %+v", items[0])
	}
}

func TestCurrentBodyStaysOnSectionWhenHistoryDiffers(t *testing.T) {
	store := newMem()
	tenant := uuid.New()
	serviceID := uuid.New()
	section := overview()
	section.BodyMD = "только текущее тело"
	store.add(tenant, serviceID, []memSection{{
		section: section,
		versions: []docs.Version{{
			ID:        oldID,
			Slug:      "overview",
			Title:     "Обзор",
			BodyMD:    olderBody,
			Source:    "init",
			CreatedAt: olderAt,
		}},
	}})
	got := request(mountDocs(docs.NewService(store)), http.MethodGet, "/api/v1/services/"+serviceID.String()+"/sections/overview", "")
	if got.Code != http.StatusOK {
		t.Fatalf("код %d %s", got.Code, got.Body.Bytes())
	}
	body := decodeSection(t, got.Body.Bytes())
	if body.BodyMD != "только текущее тело" {
		t.Fatalf("тело %q", body.BodyMD)
	}
}

func TestEmptySectionsAndMissingSlug(t *testing.T) {
	store := newMem()
	tenant := uuid.New()
	serviceID := uuid.New()
	store.add(tenant, serviceID, nil)
	handler := mountDocs(docs.NewService(store))
	list := request(handler, http.MethodGet, "/api/v1/services/"+serviceID.String()+"/sections", "")
	if list.Code != http.StatusOK {
		t.Fatalf("пустое оглавление %d %s", list.Code, list.Body.Bytes())
	}
	if strings.TrimSpace(string(list.Body.Bytes())) != `{"items":[]}` {
		t.Fatalf("тело %s", list.Body.Bytes())
	}
	missing := request(handler, http.MethodGet, "/api/v1/services/"+serviceID.String()+"/sections/overview", "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("нет раздела %d %s", missing.Code, missing.Body.Bytes())
	}
	assertErrorCode(t, missing.Body.Bytes(), "SECTION_NOT_FOUND", "Раздел не найден")
	versions := request(handler, http.MethodGet, "/api/v1/services/"+serviceID.String()+"/sections/overview/versions", "")
	if versions.Code != http.StatusNotFound {
		t.Fatalf("нет версий %d %s", versions.Code, versions.Body.Bytes())
	}
	assertErrorCode(t, versions.Body.Bytes(), "SECTION_NOT_FOUND", "Раздел не найден")
	if missing.Header().Get("X-Trace-Id") == "" || versions.Header().Get("X-Trace-Id") == "" {
		t.Fatal("нет trace у 404")
	}

	bare := overview()
	bare.SourceRefs = nil
	bare.CommitSHA = nil
	store.add(tenant, serviceID, []memSection{{section: bare}})
	got := request(handler, http.MethodGet, "/api/v1/services/"+serviceID.String()+"/sections/overview", "")
	if got.Code != http.StatusOK {
		t.Fatalf("без ссылок %d %s", got.Code, got.Body.Bytes())
	}
	if !bytes.Contains(got.Body.Bytes(), []byte(`"source_refs":[]`)) || !bytes.Contains(got.Body.Bytes(), []byte(`"commit_sha":null`)) {
		t.Fatalf("пустые поля %s", got.Body.Bytes())
	}
	history := request(handler, http.MethodGet, "/api/v1/services/"+serviceID.String()+"/sections/overview/versions", "")
	if history.Code != http.StatusOK {
		t.Fatalf("пустая история %d %s", history.Code, history.Body.Bytes())
	}
	if strings.TrimSpace(string(history.Body.Bytes())) != `{"items":[]}` {
		t.Fatalf("история %s", history.Body.Bytes())
	}
}

func TestMissingDeletedServiceAndTenant(t *testing.T) {
	store := newMem()
	tenant := uuid.New()
	live := uuid.New()
	deadService := uuid.New()
	deadTenant := uuid.New()
	store.add(tenant, live, fixture(live))
	store.add(tenant, deadService, fixture(deadService))
	store.killService(deadService)
	store.add(uuid.New(), deadTenant, fixture(deadTenant))
	store.killTenant(deadTenant)
	handler := mountDocs(docs.NewService(store))

	missing := request(handler, http.MethodGet, "/api/v1/services/"+uuid.NewString()+"/sections", "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("нет сервиса %d %s", missing.Code, missing.Body.Bytes())
	}
	assertErrorCode(t, missing.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")

	for _, id := range []uuid.UUID{deadService, deadTenant} {
		for _, path := range []string{"/sections", "/sections/overview", "/sections/overview/versions"} {
			rec := request(handler, http.MethodGet, "/api/v1/services/"+id.String()+path, "")
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s код %d %s", id, path, rec.Code, rec.Body.Bytes())
			}
			assertErrorCode(t, rec.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
			if bytes.Contains(rec.Body.Bytes(), []byte(currentBody)) || bytes.Contains(rec.Body.Bytes(), []byte(secretBody)) {
				t.Fatalf("тело удалённого в ответе %s", rec.Body.Bytes())
			}
		}
	}
	if request(handler, http.MethodGet, "/api/v1/services/"+live.String()+"/sections/overview", "").Code != http.StatusOK {
		t.Fatal("живой сервис пропал")
	}
}

func TestTenantIsolation(t *testing.T) {
	store := newMem()
	shop := uuid.New()
	payments := uuid.New()
	checkout := uuid.New()
	billing := uuid.New()
	store.add(shop, checkout, fixture(checkout))
	foreign := overview()
	foreign.Title = "Чужой"
	foreign.BodyMD = foreignBody
	foreign.BodyHash = strings.Repeat("c", 64)
	store.add(payments, billing, []memSection{{section: foreign, versions: []docs.Version{{
		ID:        oldID,
		Slug:      "overview",
		Title:     "Чужой",
		BodyMD:    foreignBody,
		Source:    "init",
		CreatedAt: olderAt,
	}}}})
	handler := mountDocs(docs.NewService(store))

	own := decodeSection(t, request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/overview", "").Body.Bytes())
	if own.BodyMD != currentBody || own.Title != "Обзор" {
		t.Fatalf("свой раздел %+v", own)
	}
	other := decodeSection(t, request(handler, http.MethodGet, "/api/v1/services/"+billing.String()+"/sections/overview", "").Body.Bytes())
	if other.BodyMD != foreignBody || other.Title != "Чужой" {
		t.Fatalf("чужой раздел %+v", other)
	}
	list := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections", "")
	if bytes.Contains(list.Body.Bytes(), []byte("Чужой")) || bytes.Contains(list.Body.Bytes(), []byte(foreignBody)) {
		t.Fatalf("чужой раздел в оглавлении %s", list.Body.Bytes())
	}
	history := request(handler, http.MethodGet, "/api/v1/services/"+billing.String()+"/sections/overview/versions", "")
	items := decodeVersions(t, history.Body.Bytes())
	if len(items) != 1 || items[0].BodyMD != foreignBody {
		t.Fatalf("чужая история %+v", items)
	}
	if bytes.Contains(history.Body.Bytes(), []byte(currentBody)) || bytes.Contains(history.Body.Bytes(), []byte(olderBody)) {
		t.Fatalf("своя история утекла %s", history.Body.Bytes())
	}
}

func TestLogsOmitSectionBody(t *testing.T) {
	var buf bytes.Buffer
	prev := logDefault(&buf)
	t.Cleanup(prev)
	store := newMem()
	tenant := uuid.New()
	serviceID := uuid.New()
	section := overview()
	section.BodyMD = secretBody
	store.add(tenant, serviceID, []memSection{{
		section: section,
		versions: []docs.Version{{
			ID:        highID,
			Slug:      "overview",
			Title:     "Обзор",
			BodyMD:    secretBody,
			Source:    "update",
			CreatedAt: newerAt,
		}},
	}})
	handler := mountDocs(docs.NewService(store))
	rec := request(handler, http.MethodGet, "/api/v1/services/"+serviceID.String()+"/sections/overview", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d %s", rec.Code, rec.Body.Bytes())
	}
	trace := rec.Header().Get("X-Trace-Id")
	text := buf.String()
	if strings.Contains(text, secretBody) || strings.Contains(text, "sample-token") || strings.Contains(text, "ciphertext") {
		t.Fatalf("секрет в логе %s", text)
	}
	line := decodeLogLine(t, text, "section")
	if line["service"] != "core" || line["level"] != "info" || line["trace_id"] != trace {
		t.Fatalf("лог %#v", line)
	}
	if line["service_id"] != serviceID.String() || line["tenant_id"] != tenant.String() || line["slug"] != "overview" {
		t.Fatalf("поля %#v", line)
	}
	if _, ok := line["ts"].(string); !ok || line["ts"] == "" {
		t.Fatalf("ts %#v", line["ts"])
	}
	list := request(handler, http.MethodGet, "/api/v1/services/"+serviceID.String()+"/sections", "")
	if list.Code != http.StatusOK {
		t.Fatalf("оглавление %d", list.Code)
	}
	versions := request(handler, http.MethodGet, "/api/v1/services/"+serviceID.String()+"/sections/overview/versions", "")
	if versions.Code != http.StatusOK {
		t.Fatalf("версии %d", versions.Code)
	}
	if decodeLogLine(t, buf.String(), "sections")["count"] != float64(1) {
		t.Fatalf("count оглавления %s", buf.String())
	}
	if decodeLogLine(t, buf.String(), "section_versions")["count"] != float64(1) {
		t.Fatalf("count версий %s", buf.String())
	}
	if strings.Contains(buf.String(), secretBody) {
		t.Fatalf("секрет после списка %s", buf.String())
	}
}

func TestInvalidPathDoesNotCallStore(t *testing.T) {
	store := newMem()
	handler := mountDocs(docs.NewService(store))
	serviceID := uuid.New()
	badSlug := request(handler, http.MethodGet, "/api/v1/services/"+serviceID.String()+"/sections/BAD", "")
	if badSlug.Code != http.StatusBadRequest {
		t.Fatalf("slug %d %s", badSlug.Code, badSlug.Body.Bytes())
	}
	assertField(t, badSlug.Body.Bytes(), "slug")
	badID := request(handler, http.MethodGet, "/api/v1/services/not-a-uuid/sections", "")
	if badID.Code != http.StatusBadRequest {
		t.Fatalf("id %d %s", badID.Code, badID.Body.Bytes())
	}
	assertField(t, badID.Body.Bytes(), "serviceId")
	if store.calls != 0 {
		t.Fatalf("store вызван %d", store.calls)
	}
	direct, err := docs.NewService(store).GetSection(context.Background(), serviceID, "BAD")
	if err == nil || direct.BodyMD != "" {
		t.Fatalf("прямой вызов %+v %v", direct, err)
	}
	var domain *httpx.Error
	if !errorAs(err, &domain) || domain.Code != "VALIDATION_ERROR" || domain.Details["field"] != "slug" {
		t.Fatalf("err %v", err)
	}
}

func TestRepoUnavailableDoesNotLeakDSN(t *testing.T) {
	const secret = "super-secret-dsn"
	repo := docs.NewRepo("postgres://daas_core:" + secret + "@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := docs.NewService(repo).ListSections(ctx, uuid.New())
	if err == nil {
		t.Fatal("ожидали ошибку подключения")
	}
	var domain *httpx.Error
	if !errorAs(err, &domain) || domain.Code != "INTERNAL" {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(domain.Message, secret) {
		t.Fatalf("секрет в ошибке %v", err)
	}
}

func TestInternalHidesDriver(t *testing.T) {
	var buf bytes.Buffer
	prev := logDefault(&buf)
	t.Cleanup(prev)
	store := newMem()
	store.fail = errDriver("postgres://daas_core:super-secret@127.0.0.1/daas password=super-secret")
	handler := mountDocs(docs.NewService(store))
	rec := request(handler, http.MethodGet, "/api/v1/services/"+uuid.NewString()+"/sections/overview", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("код %d %s", rec.Code, rec.Body.Bytes())
	}
	assertErrorCode(t, rec.Body.Bytes(), "INTERNAL", "Внутренняя ошибка")
	if bytes.Contains(rec.Body.Bytes(), []byte("super-secret")) || bytes.Contains(rec.Body.Bytes(), []byte("postgres")) {
		t.Fatalf("драйвер в ответе %s", rec.Body.Bytes())
	}
	if strings.Contains(buf.String(), "super-secret") || strings.Contains(buf.String(), "postgres://") {
		t.Fatalf("драйвер в логе %s", buf.String())
	}
}

type memStore struct {
	services map[uuid.UUID]*memService
	fail     error
	calls    int
}

type memService struct {
	tenant   uuid.UUID
	dead     bool
	sections []memSection
}

type memSection struct {
	section  docs.Section
	versions []docs.Version
}

func newMem() *memStore {
	return &memStore{services: map[uuid.UUID]*memService{}}
}

func (m *memStore) add(tenant, serviceID uuid.UUID, sections []memSection) {
	m.services[serviceID] = &memService{tenant: tenant, sections: sections}
}

func (m *memStore) killService(id uuid.UUID) {
	m.services[id].dead = true
}

func (m *memStore) killTenant(id uuid.UUID) {
	m.services[id].dead = true
}

func (m *memStore) gate(id uuid.UUID) (uuid.UUID, *memService, error) {
	m.calls++
	if m.fail != nil {
		return uuid.Nil, nil, m.fail
	}
	svc, ok := m.services[id]
	if !ok || svc.dead {
		return uuid.Nil, nil, docs.ErrServiceNotFound
	}
	return svc.tenant, svc, nil
}

func (m *memStore) List(_ context.Context, serviceID uuid.UUID) (uuid.UUID, []docs.Head, error) {
	tenant, svc, err := m.gate(serviceID)
	if err != nil {
		return uuid.Nil, nil, err
	}
	heads := make([]docs.Head, 0, len(svc.sections))
	for _, item := range svc.sections {
		section := item.section
		heads = append(heads, docs.Head{
			Slug:       section.Slug,
			Title:      section.Title,
			ParentSlug: section.ParentSlug,
			Position:   section.Position,
		})
	}
	return tenant, heads, nil
}

func (m *memStore) Get(_ context.Context, serviceID uuid.UUID, slug string) (uuid.UUID, docs.Section, error) {
	tenant, svc, err := m.gate(serviceID)
	if err != nil {
		return uuid.Nil, docs.Section{}, err
	}
	for _, item := range svc.sections {
		if item.section.Slug != slug {
			continue
		}
		out := item.section
		refs := append([]docs.SourceRef{}, out.SourceRefs...)
		for i, j := 0, len(refs)-1; i < j; i, j = i+1, j-1 {
			refs[i], refs[j] = refs[j], refs[i]
		}
		out.SourceRefs = refs
		return tenant, out, nil
	}
	return uuid.Nil, docs.Section{}, docs.ErrSectionNotFound
}

func (m *memStore) Versions(_ context.Context, serviceID uuid.UUID, slug string) (uuid.UUID, []docs.Version, error) {
	tenant, svc, err := m.gate(serviceID)
	if err != nil {
		return uuid.Nil, nil, err
	}
	for _, item := range svc.sections {
		if item.section.Slug != slug {
			continue
		}
		out := append([]docs.Version{}, item.versions...)
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		return tenant, out, nil
	}
	return uuid.Nil, nil, docs.ErrSectionNotFound
}

func fixture(serviceID uuid.UUID) []memSection {
	_ = serviceID
	parent := "overview"
	sha := "0123456789abcdef0123456789abcdef01234567"
	apiSHA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	return []memSection{
		{
			section: docs.Section{
				Slug:      "api",
				Title:     "API",
				Position:  2,
				BodyMD:    "не текущий",
				BodyHash:  strings.Repeat("b", 64),
				CommitSHA: &apiSHA,
				SourceRefs: []docs.SourceRef{
					{Path: "api.go", StartLine: 1, EndLine: 2},
				},
			},
		},
		{
			section: docs.Section{
				Slug:       "setup",
				Title:      "Установка",
				ParentSlug: &parent,
				Position:   0,
				BodyMD:     "как поставить",
				BodyHash:   strings.Repeat("d", 64),
			},
		},
		{section: overview(), versions: overviewVersions(sha)},
	}
}

func overview() docs.Section {
	sha := "0123456789abcdef0123456789abcdef01234567"
	return docs.Section{
		Slug:      "overview",
		Title:     "Обзор",
		Position:  0,
		BodyMD:    currentBody,
		BodyHash:  strings.Repeat("a", 64),
		CommitSHA: &sha,
		SourceRefs: []docs.SourceRef{
			{Path: "a.go", StartLine: 1, EndLine: 2},
			{Path: "a.go", StartLine: 3, EndLine: 4},
			{Path: "b.go", StartLine: 10, EndLine: 12},
		},
	}
}

func overviewVersions(sha string) []docs.Version {
	// Порядок в хранилище нарочно не от новой к старой.
	return []docs.Version{
		{ID: oldID, Slug: "overview", Title: "Обзор", BodyMD: olderBody, Source: "init", CreatedAt: olderAt},
		{ID: highID, Slug: "overview", Title: "Обзор", BodyMD: currentBody, CommitSHA: &sha, Source: "update", CreatedAt: newerAt},
		{ID: lowID, Slug: "overview", Title: "Обзор", BodyMD: tieBody, CommitSHA: &sha, Source: "reanalyze", CreatedAt: newerAt},
	}
}

func mountDocs(svc docs.UseCase) http.Handler {
	return httpx.New(httpx.Deps{
		Mount: func(mux *http.ServeMux) {
			docs.Mount(mux, svc)
		},
	})
}

func request(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

type headJSON struct {
	Slug       string  `json:"slug"`
	Title      string  `json:"title"`
	ParentSlug *string `json:"parent_slug"`
	Position   int     `json:"position"`
}

type refJSON struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

type sectionJSON struct {
	Slug       string    `json:"slug"`
	Title      string    `json:"title"`
	ParentSlug *string   `json:"parent_slug"`
	Position   int       `json:"position"`
	BodyMD     string    `json:"body_md"`
	BodyHash   string    `json:"body_hash"`
	CommitSHA  *string   `json:"commit_sha"`
	SourceRefs []refJSON `json:"source_refs"`
}

type versionJSON struct {
	ID        string  `json:"id"`
	Slug      string  `json:"slug"`
	Title     string  `json:"title"`
	BodyMD    string  `json:"body_md"`
	CommitSHA *string `json:"commit_sha"`
	Source    string  `json:"source"`
	CreatedAt string  `json:"created_at"`
}

func decodeHeads(t *testing.T, raw []byte) []headJSON {
	t.Helper()
	var body struct {
		Items []headJSON `json:"items"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return body.Items
}

func decodeSection(t *testing.T, raw []byte) sectionJSON {
	t.Helper()
	var body sectionJSON
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("%v %s", err, raw)
	}
	return body
}

func decodeVersions(t *testing.T, raw []byte) []versionJSON {
	t.Helper()
	var body struct {
		Items []versionJSON `json:"items"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return body.Items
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
}

func assertKeys(t *testing.T, raw []byte, keys ...string) {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != len(keys) {
		t.Fatalf("ключи %s", raw)
	}
	for _, key := range keys {
		if _, ok := body[key]; !ok {
			t.Fatalf("нет %s в %s", key, raw)
		}
	}
}

func assertTime(t *testing.T, raw string, want time.Time) {
	t.Helper()
	got, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) {
		t.Fatalf("время %s, ждали %s", got, want)
	}
}

func logDefault(buf *bytes.Buffer) func() {
	prev := slog.Default()
	slog.SetDefault(log.New(buf, "info"))
	return func() { slog.SetDefault(prev) }
}

func decodeLogLine(t *testing.T, text, msg string) map[string]any {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("лог %s: %v", line, err)
		}
		if rec["msg"] == msg {
			return rec
		}
	}
	t.Fatalf("нет msg %s в %s", msg, text)
	return nil
}

type driverError struct {
	text string
}

func (e driverError) Error() string { return e.text }

func errDriver(text string) error { return driverError{text: text} }

func errorAs(err error, target **httpx.Error) bool {
	return errors.As(err, target)
}
