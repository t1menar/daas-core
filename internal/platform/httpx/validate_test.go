package httpx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBodyLimit(t *testing.T) {
	previous := maxBodyBytes
	maxBodyBytes = 8
	t.Cleanup(func() { maxBodyBytes = previous })

	tenantID := "00000000-0000-4000-8000-000000000010"
	tooBig := strings.Repeat("a", 20)

	t.Run("тенант", func(t *testing.T) {
		rec := postTooBig(t, "/api/v1/tenants", tooBig)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
		}
		assertCode(t, rec.Body.Bytes(), "VALIDATION_ERROR")
	})
	t.Run("обновление", func(t *testing.T) {
		rec := postTooBig(t, "/api/v1/ci/services/"+tenantID+"/updates", tooBig)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
		}
		assertCode(t, rec.Body.Bytes(), "DIFF_TOO_LARGE")
	})
}

func postTooBig(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	handler := Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("обработчик увидел слишком большое тело")
	}))
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertCode(t *testing.T, body []byte, code string) {
	t.Helper()
	var top struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("json: %v %s", err, body)
	}
	if top.Error.Code != code {
		t.Fatalf("код %s тело %s", top.Error.Code, body)
	}
	if strings.Contains(strings.ToLower(string(body)), "postgres://") {
		t.Fatalf("утечка %s", body)
	}
}
