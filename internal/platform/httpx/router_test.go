package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestHealthzDoesNotTouchDependencies(t *testing.T) {
	handler := httpx.New(httpx.Deps{
		Postgres: func(context.Context) error { t.Fatal("postgres"); return nil },
		Rabbit:   func(context.Context) error { t.Fatal("rabbit"); return nil },
		Qdrant:   func(context.Context) error { t.Fatal("qdrant"); return nil },
	})
	rec := get(handler, "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d", rec.Code)
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("content-type %q", rec.Header().Get("Content-Type"))
	}
	assertHealth(t, rec.Body.Bytes())
	assertTrace(t, rec)
}

func TestTraceIDChangesPerRequest(t *testing.T) {
	handler := httpx.New(httpx.Deps{})
	first := get(handler, "/healthz")
	second := get(handler, "/healthz")
	a := assertTrace(t, first)
	b := assertTrace(t, second)
	if a == b {
		t.Fatalf("одинаковый trace id %s", a)
	}
}

func TestReadyzOK(t *testing.T) {
	var calls []string
	handler := httpx.New(httpx.Deps{
		Postgres: func(ctx context.Context) error { calls = append(calls, "postgres"); return ctx.Err() },
		Rabbit:   func(ctx context.Context) error { calls = append(calls, "rabbit"); return ctx.Err() },
		Qdrant:   func(ctx context.Context) error { calls = append(calls, "qdrant"); return ctx.Err() },
	})
	rec := get(handler, "/readyz")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	assertHealth(t, rec.Body.Bytes())
	assertTrace(t, rec)
	if len(calls) != 3 || calls[0] != "postgres" || calls[1] != "rabbit" || calls[2] != "qdrant" {
		t.Fatalf("вызовы %v", calls)
	}
}

func TestReadyzStopsOnFirstFailure(t *testing.T) {
	cases := []struct {
		name    string
		deps    httpx.Deps
		message string
	}{
		{
			name: "postgres",
			deps: httpx.Deps{
				Postgres: func(context.Context) error { return errors.New("down") },
				Rabbit:   func(context.Context) error { t.Fatal("rabbit"); return nil },
				Qdrant:   func(context.Context) error { t.Fatal("qdrant"); return nil },
			},
			message: "Postgres недоступен",
		},
		{
			name: "rabbit",
			deps: httpx.Deps{
				Postgres: func(context.Context) error { return nil },
				Rabbit:   func(context.Context) error { return errors.New("down") },
				Qdrant:   func(context.Context) error { t.Fatal("qdrant"); return nil },
			},
			message: "RabbitMQ недоступен",
		},
		{
			name: "qdrant",
			deps: httpx.Deps{
				Postgres: func(context.Context) error { return nil },
				Rabbit:   func(context.Context) error { return nil },
				Qdrant:   func(context.Context) error { return errors.New("down") },
			},
			message: "Qdrant недоступен",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(httpx.New(tc.deps), "/readyz")
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("код %d", rec.Code)
			}
			assertError(t, rec.Body.Bytes(), "NOT_READY", tc.message)
			assertTrace(t, rec)
			if rec.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("content-type %q", rec.Header().Get("Content-Type"))
			}
		})
	}
}

func TestReadyzNilProbeIsNotReady(t *testing.T) {
	rec := get(httpx.New(httpx.Deps{}), "/readyz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код %d", rec.Code)
	}
	assertError(t, rec.Body.Bytes(), "NOT_READY", "Postgres недоступен")
}

func TestReadyzObservesRequestContext(t *testing.T) {
	handler := httpx.New(httpx.Deps{
		Postgres: func(ctx context.Context) error {
			if ctx.Err() == nil {
				t.Fatal("контекст запроса не передан")
			}
			return ctx.Err()
		},
	})
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код %d", rec.Code)
	}
}

func TestDomainErrorUsesCode(t *testing.T) {
	err := &httpx.Error{Code: "NOT_READY", Message: "Postgres недоступен", Details: map[string]any{}}
	if err.Error() != "NOT_READY" {
		t.Fatalf("код %q", err.Error())
	}
	var nilErr *httpx.Error
	if nilErr.Error() != "" {
		t.Fatal("nil error")
	}
}

func TestUnknownPathKeepsTrace(t *testing.T) {
	rec := get(httpx.New(httpx.Deps{}), "/api/v1/tenants")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("код %d", rec.Code)
	}
	assertTrace(t, rec)
}

func get(handler http.Handler, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertHealth(t *testing.T, body []byte) {
	t.Helper()
	var top map[string]any
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("json: %v %s", err, body)
	}
	if len(top) != 1 || top["status"] != "ok" {
		t.Fatalf("тело %#v", top)
	}
}

func assertError(t *testing.T, body []byte, code, message string) {
	t.Helper()
	var top map[string]any
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("json: %v %s", err, body)
	}
	if len(top) != 1 {
		t.Fatalf("тело %#v", top)
	}
	raw, ok := top["error"].(map[string]any)
	if !ok {
		t.Fatalf("error %#v", top["error"])
	}
	if raw["code"] != code || raw["message"] != message {
		t.Fatalf("error %#v", raw)
	}
	details, ok := raw["details"].(map[string]any)
	if !ok || len(details) != 0 {
		t.Fatalf("details %#v", raw["details"])
	}
	if len(raw) != 3 {
		t.Fatalf("лишние поля %#v", raw)
	}
}

func assertTrace(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	id := rec.Header().Get("X-Trace-Id")
	if !uuidV4.MatchString(id) {
		t.Fatalf("X-Trace-Id %q", id)
	}
	return id
}
