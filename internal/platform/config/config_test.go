package config_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/t1menar/daas-core/internal/platform/config"
)

func TestLoadMissingDatabaseURL(t *testing.T) {
	env := validEnv()
	env = without(env, "DAAS_DATABASE_URL")

	_, err := config.Load(env)
	inv := requireInvalid(t, err)
	if !hasProblem(inv, "DAAS_DATABASE_URL", config.ReasonMissing) {
		t.Fatalf("проблемы: %+v", inv.Problems)
	}
	if strings.Contains(err.Error(), "placeholder") {
		t.Fatalf("текст ошибки содержит секрет: %s", err.Error())
	}
}

func TestLoadMissingEachRequired(t *testing.T) {
	required := []string{
		"DAAS_DATABASE_URL",
		"DAAS_MIGRATOR_DATABASE_URL",
		"DAAS_RABBITMQ_URL",
		"DAAS_TOKEN_ENCRYPTION_KEY",
	}
	for _, name := range required {
		t.Run(name, func(t *testing.T) {
			_, err := config.Load(without(validEnv(), name))
			inv := requireInvalid(t, err)
			if !hasProblem(inv, name, config.ReasonMissing) {
				t.Fatalf("проблемы: %+v", inv.Problems)
			}
		})
	}
}

func TestLoadRejectsBlankRequiredAsMissing(t *testing.T) {
	env := replace(validEnv(), "DAAS_DATABASE_URL", "")
	_, err := config.Load(env)
	inv := requireInvalid(t, err)
	if !hasProblem(inv, "DAAS_DATABASE_URL", config.ReasonMissing) {
		t.Fatalf("проблемы: %+v", inv.Problems)
	}
}

func TestLoadRejectsSecretInInvalidURL(t *testing.T) {
	env := replace(validEnv(), "DAAS_DATABASE_URL", "postgres://daas_core:supersecret@%%%")
	_, err := config.Load(env)
	inv := requireInvalid(t, err)
	if !hasProblem(inv, "DAAS_DATABASE_URL", config.ReasonURL) {
		t.Fatalf("проблемы: %+v", inv.Problems)
	}
	blob := err.Error() + fmt.Sprint(inv.Problems)
	if strings.Contains(blob, "supersecret") {
		t.Fatalf("секрет попал в ошибку: %s", blob)
	}
}

func TestLoadDefaultsAndOverrides(t *testing.T) {
	cfg, err := config.Load(validEnv())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.QdrantURL != "http://qdrant:6333" {
		t.Fatalf("qdrant url %q", cfg.QdrantURL)
	}
	if cfg.QdrantAlias != "docs_active" {
		t.Fatalf("alias %q", cfg.QdrantAlias)
	}
	if cfg.HTTPAddr != ":8080" {
		t.Fatalf("addr %q", cfg.HTTPAddr)
	}
	if cfg.LogLevel != "info" {
		t.Fatalf("level %q", cfg.LogLevel)
	}
	if cfg.PublicBaseURL != "http://localhost:8080" {
		t.Fatalf("public %q", cfg.PublicBaseURL)
	}
	if cfg.StaleAfterDays != 90 || cfg.UpdateBatchWindowSec != 30 || cfg.UpdateBatchMaxCommits != 20 {
		t.Fatalf("батч или staleness: %+v", cfg)
	}
	if cfg.UpdateBatchMaxWaitSec != 120 || cfg.UpdateDiffMaxBytes != 524288 || cfg.UpdateDiffMaxFiles != 80 {
		t.Fatalf("diff: %+v", cfg)
	}
	if cfg.UpdateDiffMaxUncompressedBytes != 5242880 || cfg.UpdateDiffMaxCompressedBytes != 1048576 {
		t.Fatalf("пределы diff: %+v", cfg)
	}
	if cfg.SSERetentionHours != 24 || cfg.SSECleanIntervalSec != 3600 || cfg.SSEHeartbeatSec != 15 {
		t.Fatalf("sse: %+v", cfg)
	}
	if cfg.JobStaleAfterSec != 90 || cfg.JobReaperIntervalSec != 60 || cfg.JobMaxAttempts != 5 {
		t.Fatalf("reaper: %+v", cfg)
	}
	if cfg.RabbitPrefetchIndex != 4 || cfg.RabbitHeartbeatSec != 30 {
		t.Fatalf("rabbit: %+v", cfg)
	}
	if cfg.RRFK != 60 || cfg.RRFDenseLimit != 40 || cfg.RRFSparseLimit != 40 || cfg.SearchLimit != 20 {
		t.Fatalf("rrf: %+v", cfg)
	}
	if cfg.ImpactDepth != 3 {
		t.Fatalf("impact %d", cfg.ImpactDepth)
	}
	if cfg.ClockFixed {
		t.Fatal("часы зафиксированы без профиля test")
	}
	if cfg.QdrantAPIKey() != "" {
		t.Fatal("ключ qdrant должен быть пустым")
	}
	prev := cfg.TokenKeyPrevious()
	if prev != nil {
		t.Fatalf("предыдущий ключ: %d байт", len(prev))
	}
	key := cfg.TokenKey()
	if len(key) != 32 || !bytes.Equal(key, bytes.Repeat([]byte{0x11}, 32)) {
		t.Fatalf("ключ не 32 байта 0x11")
	}

	over := append(validEnv(),
		"DAAS_QDRANT_URL=http://127.0.0.1:6333",
		"DAAS_QDRANT_API_KEY=qdrant-placeholder",
		"DAAS_QDRANT_ALIAS=docs_next",
		"DAAS_CORE_HTTP_ADDR=127.0.0.1:9090",
		"DAAS_LOG_LEVEL=debug",
		"DAAS_PUBLIC_BASE_URL=http://example.test:8080",
		"DAAS_STALE_AFTER_DAYS=15",
		"DAAS_UPDATE_BATCH_WINDOW_SEC=5",
		"DAAS_UPDATE_BATCH_MAX_COMMITS=3",
		"DAAS_UPDATE_BATCH_MAX_WAIT_SEC=9",
		"DAAS_UPDATE_DIFF_MAX_BYTES=10",
		"DAAS_UPDATE_DIFF_MAX_FILES=2",
		"DAAS_UPDATE_DIFF_MAX_UNCOMPRESSED_BYTES=11",
		"DAAS_UPDATE_DIFF_MAX_COMPRESSED_BYTES=12",
		"DAAS_SSE_RETENTION_HOURS=2",
		"DAAS_SSE_CLEAN_INTERVAL_SEC=3",
		"DAAS_SSE_HEARTBEAT_SEC=4",
		"DAAS_JOB_STALE_AFTER_SEC=6",
		"DAAS_JOB_REAPER_INTERVAL_SEC=7",
		"DAAS_JOB_MAX_ATTEMPTS=2",
		"DAAS_RABBIT_PREFETCH_INDEX=8",
		"DAAS_RABBIT_HEARTBEAT_SEC=9",
		"DAAS_RRF_K=7",
		"DAAS_RRF_DENSE_LIMIT=5",
		"DAAS_RRF_SPARSE_LIMIT=6",
		"DAAS_SEARCH_LIMIT=4",
		"DAAS_IMPACT_DEPTH=2",
		"DAAS_TOKEN_ENCRYPTION_KEY_PREVIOUS="+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 32)),
	)
	cfg, err = config.Load(over)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.QdrantURL != "http://127.0.0.1:6333" || cfg.QdrantAlias != "docs_next" || cfg.QdrantAPIKey() != "qdrant-placeholder" {
		t.Fatalf("qdrant override: %+v key %q", cfg.QdrantURL, cfg.QdrantAPIKey())
	}
	if cfg.HTTPAddr != "127.0.0.1:9090" || cfg.LogLevel != "debug" || cfg.PublicBaseURL != "http://example.test:8080" {
		t.Fatalf("адреса: %+v", cfg)
	}
	if cfg.StaleAfterDays != 15 || cfg.UpdateBatchWindowSec != 5 || cfg.UpdateBatchMaxCommits != 3 || cfg.UpdateBatchMaxWaitSec != 9 {
		t.Fatalf("батч override: %+v", cfg)
	}
	if cfg.UpdateDiffMaxBytes != 10 || cfg.UpdateDiffMaxFiles != 2 || cfg.UpdateDiffMaxUncompressedBytes != 11 || cfg.UpdateDiffMaxCompressedBytes != 12 {
		t.Fatalf("diff override: %+v", cfg)
	}
	if cfg.SSERetentionHours != 2 || cfg.SSECleanIntervalSec != 3 || cfg.SSEHeartbeatSec != 4 {
		t.Fatalf("sse override: %+v", cfg)
	}
	if cfg.JobStaleAfterSec != 6 || cfg.JobReaperIntervalSec != 7 || cfg.JobMaxAttempts != 2 {
		t.Fatalf("reaper override: %+v", cfg)
	}
	if cfg.RabbitPrefetchIndex != 8 || cfg.RabbitHeartbeatSec != 9 || cfg.RRFK != 7 || cfg.ImpactDepth != 2 || cfg.SearchLimit != 4 {
		t.Fatalf("прочее override: %+v", cfg)
	}
	if cfg.RRFDenseLimit != 5 || cfg.RRFSparseLimit != 6 {
		t.Fatalf("rrf override: %+v", cfg)
	}
	if !bytes.Equal(cfg.TokenKeyPrevious(), bytes.Repeat([]byte{0x22}, 32)) {
		t.Fatal("предыдущий ключ не разобран")
	}
}

func TestLoadClockOnlyInTestProfile(t *testing.T) {
	env := append(validEnv(), "DAAS_CLOCK_NOW=not-a-time")
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClockFixed {
		t.Fatal("часы прочитаны вне профиля test")
	}

	env = append(validEnv(), "DAAS_PROFILE=test", "DAAS_CLOCK_NOW=2026-12-02T00:00:00Z")
	cfg, err = config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ClockFixed {
		t.Fatal("часы не зафиксированы")
	}
	want := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	if !cfg.Clock.Equal(want) {
		t.Fatalf("clock %s", cfg.Clock)
	}

	env = append(validEnv(), "DAAS_PROFILE=test", "DAAS_CLOCK_NOW=bogus")
	_, err = config.Load(env)
	inv := requireInvalid(t, err)
	if !hasProblem(inv, "DAAS_CLOCK_NOW", config.ReasonTime) {
		t.Fatalf("проблемы: %+v", inv.Problems)
	}

	env = append(validEnv(), "DAAS_PROFILE=test")
	cfg, err = config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Profile != "test" || cfg.ClockFixed {
		t.Fatalf("профиль test без часов: %+v", cfg)
	}
}

func TestLoadRejectsBadIntsLevelAndKeys(t *testing.T) {
	cases := []struct {
		name   string
		key    string
		value  string
		reason string
	}{
		{name: "int", key: "DAAS_STALE_AFTER_DAYS", value: "secret-int-value", reason: config.ReasonInt},
		{name: "level", key: "DAAS_LOG_LEVEL", value: "verbose", reason: config.ReasonLevel},
		{name: "key", key: "DAAS_TOKEN_ENCRYPTION_KEY", value: "not-base64-secret", reason: config.ReasonKey},
		{name: "short", key: "DAAS_TOKEN_ENCRYPTION_KEY", value: base64.StdEncoding.EncodeToString([]byte("short")), reason: config.ReasonKey},
		{name: "previous", key: "DAAS_TOKEN_ENCRYPTION_KEY_PREVIOUS", value: "bad-previous-secret", reason: config.ReasonKey},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.Load(replace(validEnv(), tc.key, tc.value))
			inv := requireInvalid(t, err)
			if !hasProblem(inv, tc.key, tc.reason) {
				t.Fatalf("проблемы: %+v", inv.Problems)
			}
			blob := err.Error() + fmt.Sprint(inv.Problems)
			if strings.Contains(blob, tc.value) {
				t.Fatalf("значение попало в ошибку: %s", blob)
			}
		})
	}
}

func TestLoadLastEnvWins(t *testing.T) {
	env := append(validEnv(), "DAAS_LOG_LEVEL=error")
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LogLevel != "error" {
		t.Fatalf("level %q", cfg.LogLevel)
	}
}

func TestDescribeDatabaseURLOmitsPassword(t *testing.T) {
	info, err := config.DescribeDatabaseURL("postgres://daas_core:pwcore@postgres:5432/daas?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if info.Scheme != "postgres" || info.Host != "postgres:5432" || info.Name != "daas" || info.User != "daas_core" {
		t.Fatalf("%+v", info)
	}
	if strings.Contains(fmt.Sprintf("%+v", info), "pwcore") {
		t.Fatalf("пароль в описании: %+v", info)
	}
}

func TestLogValueOmitsSecrets(t *testing.T) {
	cfg, err := config.Load(append(validEnv(), "DAAS_QDRANT_API_KEY=qdrant-secret-value"))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	walkValue(cfg.LogValue(), func(s string) {
		texts = append(texts, s)
	})
	blob := strings.Join(texts, "\n")
	for _, secret := range []string{"pwcore", "pwmigrator", "pwrabbit", "qdrant-secret-value", "AAAA"} {
		if strings.Contains(blob, secret) {
			t.Fatalf("секрет %q в LogValue: %s", secret, blob)
		}
	}
	if !strings.Contains(blob, "daas_core") || !strings.Contains(blob, "postgres:5432") || !strings.Contains(blob, "daas") {
		t.Fatalf("dsn без пароля не залогирован: %s", blob)
	}
	if !strings.Contains(blob, "daas_migrator") {
		t.Fatalf("dsn мигратора не залогирован: %s", blob)
	}
}

func TestTokenKeyNotInFmt(t *testing.T) {
	cfg, err := config.Load(validEnv())
	if err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprintf("%+v", cfg)
	encoded := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32))
	if strings.Contains(text, encoded) || strings.Contains(text, "pwcore") || strings.Contains(text, "pwrabbit") {
		t.Fatalf("секрет в fmt: %s", text)
	}
}

func validEnv() []string {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32))
	return []string{
		"DAAS_DATABASE_URL=postgres://daas_core:pwcore@postgres:5432/daas?sslmode=disable",
		"DAAS_MIGRATOR_DATABASE_URL=postgres://daas_migrator:pwmigrator@postgres:5432/daas?sslmode=disable",
		"DAAS_RABBITMQ_URL=amqp://daas:pwrabbit@rabbitmq:5672/",
		"DAAS_TOKEN_ENCRYPTION_KEY=" + key,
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

func requireInvalid(t *testing.T, err error) *config.InvalidError {
	t.Helper()
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if err.Error() != "CONFIG_INVALID" {
		t.Fatalf("ошибка %q", err.Error())
	}
	inv, ok := err.(*config.InvalidError)
	if !ok {
		t.Fatalf("тип %T", err)
	}
	return inv
}

func hasProblem(err *config.InvalidError, env, reason string) bool {
	for _, p := range err.Problems {
		if p.Env == env && p.Reason == reason {
			return true
		}
	}
	return false
}

func walkValue(v slog.Value, fn func(string)) {
	if v.Kind() == slog.KindGroup {
		for _, attr := range v.Group() {
			walkValue(attr.Value, fn)
		}
		return
	}
	fn(v.String())
}
