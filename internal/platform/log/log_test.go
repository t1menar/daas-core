package log_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/t1menar/daas-core/internal/platform/log"
)

func TestJSONHasRequiredFields(t *testing.T) {
	var buf bytes.Buffer
	logger := log.New(&buf, "info")
	logger.Info("сервер слушает", "trace_id", "abc")

	rec := decodeLine(t, buf.Bytes())
	if rec["msg"] != "сервер слушает" {
		t.Fatalf("msg %#v", rec["msg"])
	}
	if rec["level"] != "info" {
		t.Fatalf("level %#v", rec["level"])
	}
	if rec["service"] != "core" {
		t.Fatalf("service %#v", rec["service"])
	}
	if rec["trace_id"] != "abc" {
		t.Fatalf("trace_id %#v", rec["trace_id"])
	}
	ts, ok := rec["ts"].(string)
	if !ok {
		t.Fatalf("ts %#v", rec["ts"])
	}
	parsed, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		t.Fatalf("ts %q: %v", ts, err)
	}
	if parsed.Location() != time.UTC && !parsed.Equal(parsed.UTC()) {
		t.Fatalf("ts не UTC: %s", ts)
	}
	if !strings.HasSuffix(ts, "Z") {
		t.Fatalf("ts не в UTC-записи: %s", ts)
	}
	if _, ok := rec["time"]; ok {
		t.Fatal("поле time вместо ts")
	}
}

func TestLevelNamesAndFilter(t *testing.T) {
	var buf bytes.Buffer
	logger := log.New(&buf, "error")
	logger.Info("скрыто")
	logger.Error("видно")
	lines := nonempty(buf.String())
	if len(lines) != 1 {
		t.Fatalf("строк %d: %q", len(lines), buf.String())
	}
	rec := decodeLine(t, []byte(lines[0]))
	if rec["level"] != "error" || rec["msg"] != "видно" {
		t.Fatalf("%#v", rec)
	}

	buf.Reset()
	log.New(&buf, "debug").Debug("отладка")
	rec = decodeLine(t, buf.Bytes())
	if rec["level"] != "debug" || rec["msg"] != "отладка" {
		t.Fatalf("%#v", rec)
	}

	buf.Reset()
	log.New(&buf, "warn").Warn("предупреждение")
	rec = decodeLine(t, buf.Bytes())
	if rec["level"] != "warn" {
		t.Fatalf("level %#v", rec["level"])
	}

	buf.Reset()
	log.New(&buf, "verbose").Info("осталось")
	rec = decodeLine(t, buf.Bytes())
	if rec["level"] != "info" || rec["msg"] != "осталось" {
		t.Fatalf("неизвестный уровень должен стать info: %#v", rec)
	}
}

func decodeLine(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	lines := nonempty(string(raw))
	if len(lines) != 1 {
		t.Fatalf("строк %d: %q", len(lines), raw)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("json: %v %s", err, lines[0])
	}
	for _, key := range []string{"ts", "level", "service", "msg"} {
		if _, ok := rec[key]; !ok {
			t.Fatalf("нет поля %s в %s", key, lines[0])
		}
	}
	return rec
}

func nonempty(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}
