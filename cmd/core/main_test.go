package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestRunWithoutDatabaseURL(t *testing.T) {
	var buf bytes.Buffer
	code := run(without(validEnv(), "DAAS_DATABASE_URL"), &buf)
	if code != 1 {
		t.Fatalf("код %d, лог %s", code, buf.String())
	}
	rec := decodeLog(t, buf.Bytes())
	if rec["msg"] != "CONFIG_INVALID" || rec["level"] != "error" || rec["service"] != "core" {
		t.Fatalf("лог %#v", rec)
	}
	if !strings.Contains(asString(rec["env"]), "DAAS_DATABASE_URL") {
		t.Fatalf("env %#v", rec["env"])
	}
	if strings.Contains(buf.String(), "pwcore") || strings.Contains(buf.String(), "pwrabbit") {
		t.Fatalf("секрет в логе: %s", buf.String())
	}
}

func TestProcessExitCodeWithoutDatabaseURL(t *testing.T) {
	if os.Getenv("DAAS_CORE_TEST_CHILD") == "1" {
		os.Exit(run(os.Environ(), os.Stdout))
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessExitCodeWithoutDatabaseURL$")
	cmd.Env = append(without(validEnv(), "DAAS_DATABASE_URL"), "DAAS_CORE_TEST_CHILD=1")
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("выход %v, лог %s", err, out)
	}
	if !bytes.Contains(out, []byte("CONFIG_INVALID")) {
		t.Fatalf("лог %s", out)
	}
	if bytes.Contains(out, []byte("pwcore")) || bytes.Contains(out, []byte("pwrabbit")) {
		t.Fatalf("секрет в логе: %s", out)
	}
}

func TestHealthzWhenDatabaseURLSet(t *testing.T) {
	var buf bytes.Buffer
	_, handler, code := prepare(validEnv(), &buf)
	if code != 0 || handler == nil {
		t.Fatalf("код %d лог %s", code, buf.String())
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d", rec.Code)
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" {
		t.Fatalf("status %q", body.Status)
	}
	logText := buf.String()
	if !strings.Contains(logText, "daas_core") || !strings.Contains(logText, "postgres:5432") || !strings.Contains(logText, "daas_migrator") {
		t.Fatalf("dsn без пароля не записан: %s", logText)
	}
	for _, secret := range []string{"pwcore", "pwmigrator", "pwrabbit", "qdrant-secret"} {
		if strings.Contains(logText, secret) {
			t.Fatalf("секрет %s в логе %s", secret, logText)
		}
	}
}

func TestReadyzReportsPostgres(t *testing.T) {
	env := replace(validEnv(), "DAAS_DATABASE_URL", "postgres://daas_core:pwcore@127.0.0.1:1/daas?sslmode=disable")
	env = replace(env, "DAAS_RABBITMQ_URL", "amqp://daas:pwrabbit@127.0.0.1:1/")
	env = append(env, "DAAS_QDRANT_URL=http://127.0.0.1:1")
	var buf bytes.Buffer
	_, handler, code := prepare(env, &buf)
	if code != 0 {
		t.Fatalf("код %d лог %s", code, buf.String())
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("NOT_READY")) || !bytes.Contains(rec.Body.Bytes(), []byte("Postgres недоступен")) {
		t.Fatalf("тело %s", rec.Body.Bytes())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("pwcore")) {
		t.Fatalf("пароль в ответе %s", rec.Body.Bytes())
	}
}

func TestRunStopsWhenMigrateFails(t *testing.T) {
	env := replace(validEnv(), "DAAS_MIGRATOR_DATABASE_URL", "postgres://daas_migrator:pwmigrator@127.0.0.1:1/daas?sslmode=disable")
	var buf bytes.Buffer
	code := run(env, &buf)
	if code != 1 {
		t.Fatalf("код %d лог %s", code, buf.String())
	}
	if strings.Contains(buf.String(), "pwmigrator") {
		t.Fatalf("пароль в логе: %s", buf.String())
	}
	if !strings.Contains(buf.String(), `"msg":"migrate"`) {
		t.Fatalf("нет лога migrate: %s", buf.String())
	}
}

func TestGitCredentialRouteIsWired(t *testing.T) {
	env := replace(validEnv(), "DAAS_DATABASE_URL", "postgres://daas_core:pwcore@127.0.0.1:1/daas?sslmode=disable&connect_timeout=1")
	var buf bytes.Buffer
	_, handler, code := prepare(env, &buf)
	if code != 0 || handler == nil {
		t.Fatalf("код %d лог %s", code, buf.String())
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/internal/tenants/00000000-0000-4000-8000-000000000099/git-credential", nil))
	if rec.Code == http.StatusNotFound && bytes.Contains(rec.Body.Bytes(), []byte("SERVICE_NOT_FOUND")) {
		t.Fatal("маршрут git-credential не подключён")
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("pwcore")) || bytes.Contains(buf.Bytes(), []byte("pwcore")) {
		t.Fatalf("пароль в ответе %s лог %s", rec.Body.Bytes(), buf.Bytes())
	}
	post := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tenants", strings.NewReader(`{"name":"shop","deploy_token":"sample-token"}`))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(post, req)
	if post.Code == http.StatusNotFound && bytes.Contains(post.Body.Bytes(), []byte("SERVICE_NOT_FOUND")) {
		t.Fatal("маршрут создания тенанта не подключён")
	}
	if bytes.Contains(post.Body.Bytes(), []byte("sample-token")) || bytes.Contains(buf.Bytes(), []byte("sample-token")) {
		t.Fatalf("токен в ответе %s лог %s", post.Body.Bytes(), buf.Bytes())
	}
}

func TestServeHealthz(t *testing.T) {
	var buf bytes.Buffer
	_, handler, code := prepare(validEnv(), &buf)
	if code != 0 {
		t.Fatal(buf.String())
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go func() {
		_ = server.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = server.Close()
	})
	resp, err := http.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"status":"ok"`)) {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Trace-Id") == "" {
		t.Fatal("нет X-Trace-Id")
	}
}

func decodeLog(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("строк %d: %s", len(lines), raw)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func validEnv() []string {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32))
	return []string{
		"DAAS_DATABASE_URL=postgres://daas_core:pwcore@postgres:5432/daas?sslmode=disable",
		"DAAS_MIGRATOR_DATABASE_URL=postgres://daas_migrator:pwmigrator@postgres:5432/daas?sslmode=disable",
		"DAAS_RABBITMQ_URL=amqp://daas:pwrabbit@rabbitmq:5672/",
		"DAAS_TOKEN_ENCRYPTION_KEY=" + key,
		"DAAS_QDRANT_API_KEY=qdrant-secret",
	}
}

func without(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, item := range env {
		if strings.HasPrefix(item, prefix) {
			continue
		}
		out = append(out, item)
	}
	return out
}

func replace(env []string, key, value string) []string {
	return append(without(env, key), key+"="+value)
}
