package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

func TestACCore028TenantWithoutName(t *testing.T) {
	handler := httpx.New(httpx.Deps{})
	bodies := []string{
		``,
		`{}`,
		`{"deploy_token":""}`,
		`{"name":""}`,
		`{"name":"   "}`,
		`{"name":null}`,
	}
	for _, body := range bodies {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tenants", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("тело %q: код %d, ответ %s", body, rec.Code, rec.Body.Bytes())
		}
		assertField(t, rec.Body.Bytes(), "VALIDATION_ERROR", "name")
		assertNoLeak(t, rec.Body.Bytes())
		assertTrace(t, rec)
		if rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("content-type %q", rec.Header().Get("Content-Type"))
		}
	}
}

func TestACCore044PostgresNotReady(t *testing.T) {
	handler := httpx.New(httpx.Deps{
		Postgres: func(context.Context) error { return errors.New("connect: postgres://daas:pwcore@127.0.0.1/db") },
		Rabbit:   func(context.Context) error { t.Fatal("rabbit"); return nil },
		Qdrant:   func(context.Context) error { t.Fatal("qdrant"); return nil },
	})
	rec := get(handler, "/readyz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertError(t, rec.Body.Bytes(), "NOT_READY", "Postgres недоступен")
	assertNoLeak(t, rec.Body.Bytes())
	assertTrace(t, rec)
}

func TestValidTenantBodyIsNotValidationError(t *testing.T) {
	handler := httpx.New(httpx.Deps{})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tenants", strings.NewReader(`{"name":"shop","deploy_token":""}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code == http.StatusBadRequest {
		t.Fatalf("валидное тело отклонено: %s", rec.Body.Bytes())
	}
	assertError(t, rec.Body.Bytes(), "SERVICE_NOT_FOUND", "Ресурс не найден")
	if bytes.Contains(rec.Body.Bytes(), []byte("page not found")) {
		t.Fatalf("текст ServeMux: %s", rec.Body.Bytes())
	}
}

func TestUnknownPathIsJSONEnvelope(t *testing.T) {
	rec := get(httpx.New(httpx.Deps{}), "/no-such")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("код %d", rec.Code)
	}
	assertError(t, rec.Body.Bytes(), "SERVICE_NOT_FOUND", "Ресурс не найден")
	assertTrace(t, rec)
	if bytes.Contains(rec.Body.Bytes(), []byte("page not found")) {
		t.Fatalf("текст ServeMux: %s", rec.Body.Bytes())
	}
}

func TestMethodNotAllowedIsJSONEnvelope(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/healthz", nil)
	httpx.New(httpx.Deps{}).ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertError(t, rec.Body.Bytes(), "VALIDATION_ERROR", "Метод не поддерживается")
	assertTrace(t, rec)
	if bytes.Contains(rec.Body.Bytes(), []byte("Method Not Allowed")) {
		t.Fatalf("текст ServeMux: %s", rec.Body.Bytes())
	}
}

func TestPanicBecomesInternalWithoutStack(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	handler := httpx.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("postgres://daas:pwcore@127.0.0.1/db goroutine 1 runtime/debug.Stack")
	}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/boom", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("код %d", rec.Code)
	}
	assertError(t, rec.Body.Bytes(), "INTERNAL", "Внутренняя ошибка")
	assertNoLeak(t, rec.Body.Bytes())
	assertTrace(t, rec)
	if logs.Len() == 0 || !bytes.Contains(logs.Bytes(), []byte("panic")) {
		t.Fatalf("нет лога panic: %s", logs.Bytes())
	}
	if bytes.Contains(logs.Bytes(), []byte("pwcore")) || bytes.Contains(logs.Bytes(), []byte("goroutine")) {
		t.Fatalf("секрет или стек в логе: %s", logs.Bytes())
	}
}

func TestPlainServerErrorDoesNotLeakDriver(t *testing.T) {
	handler := httpx.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "pq: password=pwcore postgres://daas:pwcore@db/daas", http.StatusInternalServerError)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("код %d", rec.Code)
	}
	assertError(t, rec.Body.Bytes(), "INTERNAL", "Внутренняя ошибка")
	assertNoLeak(t, rec.Body.Bytes())
}

func TestPlainPayloadTooLargeBecomesDiffError(t *testing.T) {
	handler := httpx.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gzip limit postgres://secret", http.StatusRequestEntityTooLarge)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertError(t, rec.Body.Bytes(), "DIFF_TOO_LARGE", "Сжатый diff больше предела")
	assertNoLeak(t, rec.Body.Bytes())
}

func TestPlainUnprocessableBecomesValidation(t *testing.T) {
	handler := httpx.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "schema", http.StatusUnprocessableEntity)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertError(t, rec.Body.Bytes(), "VALIDATION_ERROR", "Некорректный запрос")
	if bytes.Contains(rec.Body.Bytes(), []byte("schema")) {
		t.Fatalf("исходный текст: %s", rec.Body.Bytes())
	}
}

func TestWriteErrorStripsSecretsAndStack(t *testing.T) {
	rec := httptest.NewRecorder()
	httpx.WriteError(rec, http.StatusBadRequest, "VALIDATION_ERROR", "Поле name обязательно", map[string]any{
		"field":    "name",
		"password": "pwcore",
		"stack":    "goroutine 1 [running]:\nmain.go:10",
		"token":    "postgres://daas:pwcore@db/daas",
	})
	assertField(t, rec.Body.Bytes(), "VALIDATION_ERROR", "name")
	assertNoLeak(t, rec.Body.Bytes())
}

func TestInternalHidesDriverText(t *testing.T) {
	rec := httptest.NewRecorder()
	httpx.WriteError(rec, 0, "INTERNAL", "pq: password=pwcore", map[string]any{"err": "amqp://daas:pwrabbit@rabbit/"})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("код %d", rec.Code)
	}
	assertError(t, rec.Body.Bytes(), "INTERNAL", "Внутренняя ошибка")
	assertNoLeak(t, rec.Body.Bytes())
}

func TestUnknownCodeBecomesInternal(t *testing.T) {
	rec := httptest.NewRecorder()
	httpx.WriteError(rec, http.StatusBadRequest, "NO_SUCH_CODE", "postgres://secret", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertError(t, rec.Body.Bytes(), "INTERNAL", "Внутренняя ошибка")
	assertNoLeak(t, rec.Body.Bytes())
}

func TestCatalogCoversContractCodes(t *testing.T) {
	cases := []struct {
		code   string
		status int
	}{
		{"VALIDATION_ERROR", 400},
		{"TENANT_NOT_FOUND", 404},
		{"SERVICE_NOT_FOUND", 404},
		{"SECTION_NOT_FOUND", 404},
		{"JOB_NOT_FOUND", 404},
		{"STUB_NOT_FOUND", 404},
		{"DLQ_NOT_FOUND", 404},
		{"CONFLICT", 409},
		{"EVENT_ID_EXPIRED", 409},
		{"SERVICE_NOT_READY", 409},
		{"BRANCH_MISMATCH", 409},
		{"JOB_NOT_RETRYABLE", 409},
		{"JOB_NOT_CANCELLABLE", 409},
		{"DIFF_TOO_LARGE", 413},
		{"NOT_READY", 503},
		{"TOKEN_DECRYPT_FAILED", 500},
		{"INTERNAL", 500},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		httpx.WriteError(rec, 0, tc.code, "", nil)
		if rec.Code != tc.status {
			t.Fatalf("%s: код %d", tc.code, rec.Code)
		}
		env := decodeEnv(t, rec.Body.Bytes())
		if env.Code != tc.code {
			t.Fatalf("%s: код ответа %s", tc.code, env.Code)
		}
		if env.Message == "" || !hasCyrillic(env.Message) {
			t.Fatalf("%s: сообщение %q", tc.code, env.Message)
		}
		if env.Details == nil {
			t.Fatalf("%s: details null", tc.code)
		}
	}
}

func TestOpenAPIBodyAndQueryValidation(t *testing.T) {
	handler := httpx.New(httpx.Deps{})
	tenant := "00000000-0000-4000-8000-000000000010"
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		field  string
	}{
		{
			name:   "repo_url",
			method: http.MethodPost,
			path:   "/api/v1/tenants/" + tenant + "/services",
			body:   `{"name":"checkout","repo_url":"http://example.com/a"}`,
			field:  "repo_url",
		},
		{
			name:   "поиск",
			method: http.MethodPost,
			path:   "/api/v1/search",
			body:   `{"query":"   "}`,
			field:  "query",
		},
		{
			name:   "sha",
			method: http.MethodPost,
			path:   "/api/v1/ci/services/" + tenant + "/updates",
			body:   `{"sha":"ZZ","branch":"main","files":[]}`,
			field:  "sha",
		},
		{
			name:   "tenantId",
			method: http.MethodGet,
			path:   "/api/v1/tenants/not-uuid",
			field:  "tenantId",
		},
		{
			name:   "limit",
			method: http.MethodGet,
			path:   "/api/v1/tenants/" + tenant + "/services?limit=0",
			field:  "limit",
		},
		{
			name:   "status",
			method: http.MethodGet,
			path:   "/api/v1/ops/jobs?status=nope",
			field:  "status",
		},
		{
			name:   "slug",
			method: http.MethodGet,
			path:   "/api/v1/services/" + tenant + "/sections/BAD",
			field:  "slug",
		},
		{
			name:   "link",
			method: http.MethodPost,
			path:   "/api/v1/ops/stubs/" + tenant + "/link",
			body:   `{}`,
			field:  "service_id",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
			}
			assertField(t, rec.Body.Bytes(), "VALIDATION_ERROR", tc.field)
			assertTrace(t, rec)
		})
	}
}

func TestSeveralInvalidFieldsOmitSingleField(t *testing.T) {
	handler := httpx.New(httpx.Deps{})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tenants", strings.NewReader(`{"extra":1,"deploy_token":1}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("код %d", rec.Code)
	}
	env := decodeEnv(t, rec.Body.Bytes())
	if env.Code != "VALIDATION_ERROR" || env.Message != "Некорректный запрос" {
		t.Fatalf("конверт %#v", env)
	}
	if _, ok := env.Details["field"]; ok {
		t.Fatalf("одно поле при нескольких ошибках: %#v", env.Details)
	}
}

func TestBrokenJSONIsValidation(t *testing.T) {
	handler := httpx.New(httpx.Deps{})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tenants", strings.NewReader(`{`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("код %d", rec.Code)
	}
	assertError(t, rec.Body.Bytes(), "VALIDATION_ERROR", "Некорректный запрос")
}

func TestDomainEnvelopeIsPreserved(t *testing.T) {
	handler := httpx.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteError(w, http.StatusNotFound, "TENANT_NOT_FOUND", "Тенант не найден", map[string]any{})
	}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/00000000-0000-4000-8000-000000000010", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertError(t, rec.Body.Bytes(), "TENANT_NOT_FOUND", "Тенант не найден")
	assertTrace(t, rec)
}

func TestDomainErrorRoundTrip(t *testing.T) {
	err := &httpx.Error{Code: "CONFLICT", Message: "Имя уже занято", Details: map[string]any{"field": "aliases"}}
	if err.Error() != "CONFLICT" {
		t.Fatalf("код %s", err.Error())
	}
	rec := httptest.NewRecorder()
	httpx.WriteDomain(rec, err)
	if rec.Code != http.StatusConflict {
		t.Fatalf("код %d", rec.Code)
	}
	assertField(t, rec.Body.Bytes(), "CONFLICT", "aliases")
}

func assertField(t *testing.T, body []byte, code, field string) {
	t.Helper()
	env := decodeEnv(t, body)
	if env.Code != code {
		t.Fatalf("код %s тело %s", env.Code, body)
	}
	if env.Message == "" || !hasCyrillic(env.Message) {
		t.Fatalf("сообщение %q", env.Message)
	}
	if env.Details["field"] != field {
		t.Fatalf("field %#v тело %s", env.Details["field"], body)
	}
}

func decodeEnv(t *testing.T, body []byte) struct {
	Code    string
	Message string
	Details map[string]any
} {
	t.Helper()
	var top struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("json: %v %s", err, body)
	}
	return struct {
		Code    string
		Message string
		Details map[string]any
	}{top.Error.Code, top.Error.Message, top.Error.Details}
}

func assertNoLeak(t *testing.T, body []byte) {
	t.Helper()
	text := strings.ToLower(string(body))
	for _, marker := range []string{"pwcore", "pwrabbit", "postgres://", "amqp://", "goroutine", "runtime/", ".go:", "password"} {
		if strings.Contains(text, marker) {
			t.Fatalf("утечка %s в %s", marker, body)
		}
	}
}

func hasCyrillic(s string) bool {
	for _, r := range s {
		if r >= 'А' && r <= 'я' || r == 'ё' || r == 'Ё' {
			return true
		}
	}
	return false
}
