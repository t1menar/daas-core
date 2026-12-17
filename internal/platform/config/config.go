package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/t1menar/daas-core/internal/platform/crypto"
)

const (
	// ReasonMissing значит, что обязательная переменная пустая.
	ReasonMissing = "не задана"
	// ReasonURL значит, что значение не разбирается как URL.
	ReasonURL = "некорректный url"
	// ReasonInt значит, что значение не целое число.
	ReasonInt = "некорректное целое"
	// ReasonLevel значит, что уровень лога вне списка debug, info, warn, error.
	ReasonLevel = "недопустимый уровень"
	// ReasonKey значит, что ключ не декодируется в 32 байта.
	ReasonKey = "некорректный ключ"
	// ReasonTime значит, что момент не в формате RFC3339.
	ReasonTime = "некорректное время"
)

// Problem описывает одну переменную, из-за которой старт невозможен.
type Problem struct {
	Env    string
	Reason string
}

// InvalidError собирает ошибки окружения. Текст ошибки не содержит значений.
type InvalidError struct {
	Problems []Problem
}

// Error возвращает код CONFIG_INVALID.
func (e *InvalidError) Error() string {
	return "CONFIG_INVALID"
}

// URLInfo это схема, хост, имя базы и пользователь без пароля.
type URLInfo struct {
	Scheme string
	Host   string
	Name   string
	User   string
}

// Config хранит настройки процесса. Секреты и DSN лежат в неэкспортируемых полях.
type Config struct {
	QdrantURL                      string
	QdrantAlias                    string
	HTTPAddr                       string
	LogLevel                       string
	PublicBaseURL                  string
	Profile                        string
	Clock                          time.Time
	ClockFixed                     bool
	StaleAfterDays                 int
	UpdateBatchWindowSec           int
	UpdateBatchMaxCommits          int
	UpdateBatchMaxWaitSec          int
	UpdateDiffMaxBytes             int
	UpdateDiffMaxFiles             int
	UpdateDiffMaxUncompressedBytes int
	UpdateDiffMaxCompressedBytes   int
	SSERetentionHours              int
	SSECleanIntervalSec            int
	SSEHeartbeatSec                int
	JobStaleAfterSec               int
	JobReaperIntervalSec           int
	JobMaxAttempts                 int
	RabbitPrefetchIndex            int
	RabbitHeartbeatSec             int
	RRFK                           int
	RRFDenseLimit                  int
	RRFSparseLimit                 int
	SearchLimit                    int
	ImpactDepth                    int

	databaseURL         string
	migratorDatabaseURL string
	rabbitMQURL         string
	qdrantAPIKey        string
	tokenKey            []byte
	tokenKeyPrevious    []byte
}

// DatabaseURL возвращает DSN роли daas_core.
func (c Config) DatabaseURL() string { return c.databaseURL }

// MigratorDatabaseURL возвращает DSN роли daas_migrator.
func (c Config) MigratorDatabaseURL() string { return c.migratorDatabaseURL }

// RabbitMQURL возвращает AMQP URL.
func (c Config) RabbitMQURL() string { return c.rabbitMQURL }

// QdrantAPIKey возвращает ключ Qdrant. Пустая строка значит ключа нет.
func (c Config) QdrantAPIKey() string { return c.qdrantAPIKey }

// TokenKey возвращает копию текущего ключа шифрования.
func (c Config) TokenKey() []byte {
	if c.tokenKey == nil {
		return nil
	}
	out := make([]byte, len(c.tokenKey))
	copy(out, c.tokenKey)
	return out
}

// TokenKeyPrevious возвращает копию предыдущего ключа или nil.
func (c Config) TokenKeyPrevious() []byte {
	if c.tokenKeyPrevious == nil {
		return nil
	}
	out := make([]byte, len(c.tokenKeyPrevious))
	copy(out, c.tokenKeyPrevious)
	return out
}

// Format печатает конфигурацию без паролей, ключей и ciphertext.
func (c Config) Format(state fmt.State, _ rune) {
	db := describe(c.databaseURL)
	mig := describe(c.migratorDatabaseURL)
	rabbit := describe(c.rabbitMQURL)
	_, _ = fmt.Fprintf(state, "config database=%s://%s@%s/%s migrator=%s://%s@%s/%s rabbit=%s://%s@%s qdrant=%s http=%s level=%s",
		db.Scheme, db.User, db.Host, db.Name,
		mig.Scheme, mig.User, mig.Host, mig.Name,
		rabbit.Scheme, rabbit.User, rabbit.Host,
		c.QdrantURL, c.HTTPAddr, c.LogLevel)
}

// LogValue пишет DSN без пароля и не пишет ключи.
func (c Config) LogValue() slog.Value {
	db := describe(c.databaseURL)
	mig := describe(c.migratorDatabaseURL)
	rabbit := describe(c.rabbitMQURL)
	return slog.GroupValue(
		slog.String("database_scheme", db.Scheme),
		slog.String("database_host", db.Host),
		slog.String("database_name", db.Name),
		slog.String("database_user", db.User),
		slog.String("migrator_scheme", mig.Scheme),
		slog.String("migrator_host", mig.Host),
		slog.String("migrator_name", mig.Name),
		slog.String("migrator_user", mig.User),
		slog.String("rabbit_scheme", rabbit.Scheme),
		slog.String("rabbit_host", rabbit.Host),
		slog.String("rabbit_user", rabbit.User),
		slog.String("qdrant_url", c.QdrantURL),
		slog.String("http_addr", c.HTTPAddr),
		slog.String("log_level", c.LogLevel),
	)
}

// DescribeDatabaseURL разбирает DSN на схему, хост, имя базы и пользователя.
func DescribeDatabaseURL(raw string) (URLInfo, error) {
	return parseURL(raw, true)
}

// Load читает конфигурацию core только из переменных окружения.
// Пустая строка значит, что переменная не задана. При ошибке значения секретов не возвращаются.
func Load(environ []string) (Config, error) {
	env := mapEnv(environ)
	var problems []Problem
	var cfg Config

	cfg.databaseURL = requiredURL(env, "DAAS_DATABASE_URL", true, &problems)
	cfg.migratorDatabaseURL = requiredURL(env, "DAAS_MIGRATOR_DATABASE_URL", true, &problems)
	cfg.rabbitMQURL = requiredURL(env, "DAAS_RABBITMQ_URL", false, &problems)
	cfg.QdrantURL = defaultURL(env, "DAAS_QDRANT_URL", "http://qdrant:6333", false, &problems)
	cfg.qdrantAPIKey = optional(env, "DAAS_QDRANT_API_KEY")
	cfg.QdrantAlias = withDefault(env, "DAAS_QDRANT_ALIAS", "docs_active")
	cfg.tokenKey = requiredKey(env, "DAAS_TOKEN_ENCRYPTION_KEY", &problems)
	cfg.tokenKeyPrevious = optionalKey(env, "DAAS_TOKEN_ENCRYPTION_KEY_PREVIOUS", &problems)

	cfg.UpdateBatchWindowSec = integer(env, "DAAS_UPDATE_BATCH_WINDOW_SEC", 30, &problems)
	cfg.UpdateBatchMaxCommits = integer(env, "DAAS_UPDATE_BATCH_MAX_COMMITS", 20, &problems)
	cfg.UpdateBatchMaxWaitSec = integer(env, "DAAS_UPDATE_BATCH_MAX_WAIT_SEC", 120, &problems)
	cfg.UpdateDiffMaxBytes = integer(env, "DAAS_UPDATE_DIFF_MAX_BYTES", 524288, &problems)
	cfg.UpdateDiffMaxFiles = integer(env, "DAAS_UPDATE_DIFF_MAX_FILES", 80, &problems)
	cfg.UpdateDiffMaxUncompressedBytes = integer(env, "DAAS_UPDATE_DIFF_MAX_UNCOMPRESSED_BYTES", 5242880, &problems)
	cfg.UpdateDiffMaxCompressedBytes = integer(env, "DAAS_UPDATE_DIFF_MAX_COMPRESSED_BYTES", 1048576, &problems)
	cfg.StaleAfterDays = integer(env, "DAAS_STALE_AFTER_DAYS", 90, &problems)
	cfg.SSERetentionHours = integer(env, "DAAS_SSE_RETENTION_HOURS", 24, &problems)
	cfg.SSECleanIntervalSec = integer(env, "DAAS_SSE_CLEAN_INTERVAL_SEC", 3600, &problems)
	cfg.SSEHeartbeatSec = integer(env, "DAAS_SSE_HEARTBEAT_SEC", 15, &problems)
	cfg.JobStaleAfterSec = integer(env, "DAAS_JOB_STALE_AFTER_SEC", 90, &problems)
	cfg.JobReaperIntervalSec = integer(env, "DAAS_JOB_REAPER_INTERVAL_SEC", 60, &problems)
	cfg.JobMaxAttempts = integer(env, "DAAS_JOB_MAX_ATTEMPTS", 5, &problems)
	cfg.RabbitPrefetchIndex = integer(env, "DAAS_RABBIT_PREFETCH_INDEX", 4, &problems)
	cfg.RabbitHeartbeatSec = integer(env, "DAAS_RABBIT_HEARTBEAT_SEC", 30, &problems)
	cfg.RRFK = integer(env, "DAAS_RRF_K", 60, &problems)
	cfg.RRFDenseLimit = integer(env, "DAAS_RRF_DENSE_LIMIT", 40, &problems)
	cfg.RRFSparseLimit = integer(env, "DAAS_RRF_SPARSE_LIMIT", 40, &problems)
	cfg.SearchLimit = integer(env, "DAAS_SEARCH_LIMIT", 20, &problems)
	cfg.ImpactDepth = integer(env, "DAAS_IMPACT_DEPTH", 3, &problems)

	cfg.Profile = optional(env, "DAAS_PROFILE")
	if cfg.Profile == "test" {
		if raw, ok := lookup(env, "DAAS_CLOCK_NOW"); ok {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				parsed, err = time.Parse(time.RFC3339Nano, raw)
			}
			if err != nil {
				problems = append(problems, Problem{Env: "DAAS_CLOCK_NOW", Reason: ReasonTime})
			} else {
				cfg.Clock = parsed.UTC()
				cfg.ClockFixed = true
			}
		}
	}

	cfg.PublicBaseURL = defaultURL(env, "DAAS_PUBLIC_BASE_URL", "http://localhost:8080", false, &problems)
	cfg.HTTPAddr = withDefault(env, "DAAS_CORE_HTTP_ADDR", ":8080")
	cfg.LogLevel = logLevel(env, &problems)

	if len(problems) > 0 {
		return Config{}, &InvalidError{Problems: problems}
	}
	return cfg, nil
}

func mapEnv(environ []string) map[string]string {
	out := make(map[string]string, len(environ))
	for _, item := range environ {
		key, val, ok := strings.Cut(item, "=")
		if !ok || key == "" {
			continue
		}
		out[key] = val
	}
	return out
}

func lookup(env map[string]string, key string) (string, bool) {
	val, ok := env[key]
	if !ok || val == "" {
		return "", false
	}
	return val, true
}

func optional(env map[string]string, key string) string {
	val, _ := lookup(env, key)
	return val
}

func withDefault(env map[string]string, key, fallback string) string {
	if val, ok := lookup(env, key); ok {
		return val
	}
	return fallback
}

func requiredURL(env map[string]string, key string, needName bool, problems *[]Problem) string {
	raw, ok := lookup(env, key)
	if !ok {
		*problems = append(*problems, Problem{Env: key, Reason: ReasonMissing})
		return ""
	}
	if _, err := parseURL(raw, needName); err != nil {
		*problems = append(*problems, Problem{Env: key, Reason: ReasonURL})
		return ""
	}
	return raw
}

func defaultURL(env map[string]string, key, fallback string, needName bool, problems *[]Problem) string {
	raw := withDefault(env, key, fallback)
	if _, err := parseURL(raw, needName); err != nil {
		*problems = append(*problems, Problem{Env: key, Reason: ReasonURL})
		return ""
	}
	return raw
}

func requiredKey(env map[string]string, key string, problems *[]Problem) []byte {
	raw, ok := lookup(env, key)
	if !ok {
		*problems = append(*problems, Problem{Env: key, Reason: ReasonMissing})
		return nil
	}
	decoded, err := crypto.ParseKey(raw)
	if err != nil {
		*problems = append(*problems, Problem{Env: key, Reason: ReasonKey})
		return nil
	}
	return decoded
}

func optionalKey(env map[string]string, key string, problems *[]Problem) []byte {
	raw, ok := lookup(env, key)
	if !ok {
		return nil
	}
	decoded, err := crypto.ParseKey(raw)
	if err != nil {
		*problems = append(*problems, Problem{Env: key, Reason: ReasonKey})
		return nil
	}
	return decoded
}

func integer(env map[string]string, key string, fallback int, problems *[]Problem) int {
	raw, ok := lookup(env, key)
	if !ok {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		*problems = append(*problems, Problem{Env: key, Reason: ReasonInt})
		return fallback
	}
	return n
}

func logLevel(env map[string]string, problems *[]Problem) string {
	level := withDefault(env, "DAAS_LOG_LEVEL", "info")
	switch level {
	case "debug", "info", "warn", "error":
		return level
	default:
		*problems = append(*problems, Problem{Env: "DAAS_LOG_LEVEL", Reason: ReasonLevel})
		return ""
	}
}

func parseURL(raw string, needName bool) (URLInfo, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return URLInfo{}, errURL
	}
	name := strings.TrimPrefix(parsed.Path, "/")
	if needName && name == "" {
		return URLInfo{}, errURL
	}
	user := ""
	if parsed.User != nil {
		user = parsed.User.Username()
	}
	return URLInfo{Scheme: parsed.Scheme, Host: parsed.Host, Name: name, User: user}, nil
}

func describe(raw string) URLInfo {
	info, err := parseURL(raw, false)
	if err != nil {
		return URLInfo{}
	}
	return info
}

type urlError struct{}

func (urlError) Error() string { return ReasonURL }

var errURL = urlError{}
