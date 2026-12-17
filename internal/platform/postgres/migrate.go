package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres" // регистрация драйвера postgres
	"github.com/golang-migrate/migrate/v4/source/iofs"

	"github.com/t1menar/daas-core/migrations"
)

const (
	directionUp = iota
	directionDown
)

const (
	connectTimeoutSec = "5"
	redactedErrLimit  = 500
)

// Migrate применяет pending-миграции ролью из dsn и возвращает текущую версию.
// Ошибка не содержит пароль и DSN. Повторный вызов на актуальной схеме возвращает ту же версию.
func Migrate(ctx context.Context, dsn string) (uint, error) {
	return runMigration(ctx, dsn, directionUp)
}

func migrateDown(ctx context.Context, dsn string) error {
	_, err := runMigration(ctx, dsn, directionDown)
	return err
}

func runMigration(ctx context.Context, dsn string, direction int) (uint, error) {
	if err := ctx.Err(); err != nil {
		return 0, redact(dsn, err)
	}
	m, err := newMigrator(dsn)
	if err != nil {
		return 0, redact(dsn, err)
	}
	var stepErr error
	if direction == directionUp {
		stepErr = m.Up()
	} else {
		stepErr = m.Down()
	}
	var version uint
	var dirty bool
	var versionErr error
	if stepErr == nil || errors.Is(stepErr, migrate.ErrNoChange) {
		version, dirty, versionErr = m.Version()
	}
	sourceErr, dbErr := m.Close()
	if stepErr != nil && !errors.Is(stepErr, migrate.ErrNoChange) {
		return 0, redact(dsn, stepErr)
	}
	if direction == directionDown {
		if versionErr != nil && !errors.Is(versionErr, migrate.ErrNilVersion) {
			return 0, redact(dsn, versionErr)
		}
		if closeErr := firstErr(sourceErr, dbErr); closeErr != nil {
			return 0, redact(dsn, closeErr)
		}
		return 0, nil
	}
	if versionErr != nil {
		return 0, redact(dsn, versionErr)
	}
	if dirty {
		return version, fmt.Errorf("схема миграций грязная, версия %d", version)
	}
	if closeErr := firstErr(sourceErr, dbErr); closeErr != nil {
		return 0, redact(dsn, closeErr)
	}
	return version, nil
}

func newMigrator(dsn string) (*migrate.Migrate, error) {
	src, err := iofs.New(migrations.FS, ".")
	if err != nil {
		return nil, fmt.Errorf("источник миграций: %w", err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", src, withConnectTimeout(dsn))
	if err != nil {
		return nil, fmt.Errorf("подключение мигратора: %w", err)
	}
	return m, nil
}

func withConnectTimeout(dsn string) string {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return dsn
	}
	query := parsed.Query()
	if query.Get("connect_timeout") == "" {
		query.Set("connect_timeout", connectTimeoutSec)
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func redact(dsn string, err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	parsed, parseErr := url.Parse(dsn)
	if parseErr == nil {
		msg = strings.ReplaceAll(msg, dsn, "redacted")
		adjusted := withConnectTimeout(dsn)
		msg = strings.ReplaceAll(msg, adjusted, "redacted")
		if parsed.User != nil {
			if password, ok := parsed.User.Password(); ok && password != "" {
				msg = strings.ReplaceAll(msg, password, "redacted")
				msg = strings.ReplaceAll(msg, url.QueryEscape(password), "redacted")
			}
		}
	}
	if utf8.RuneCountInString(msg) > redactedErrLimit {
		msg = string([]rune(msg)[:redactedErrLimit]) + "..."
	}
	return errors.New(msg)
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
