package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const testRolePassword = "change-me"

func TestMigrate(t *testing.T) {
	adminDSN := os.Getenv("DAAS_TEST_DATABASE_URL")
	if adminDSN == "" {
		t.Fatal("DAAS_TEST_DATABASE_URL не задан: нужен PostgreSQL 16")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("подключение к PostgreSQL: %v", redactTestDSN(adminDSN, err))
	}
	t.Cleanup(func() {
		_ = admin.Close(context.Background())
	})

	var serverVersion string
	if err := admin.QueryRow(ctx, "SHOW server_version").Scan(&serverVersion); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(serverVersion, "16.") {
		t.Fatalf("нужен PostgreSQL 16, сейчас %s", serverVersion)
	}

	ensureRole(ctx, t, admin, "daas_core", false)
	ensureRole(ctx, t, admin, "daas_analyzer", false)
	ensureRole(ctx, t, admin, "daas_migrator", true)

	dbName := fmt.Sprintf("daas_m_%d", time.Now().UnixNano())
	ident := pgx.Identifier{dbName}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident+" OWNER daas_migrator"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer dropCancel()
		_, _ = admin.Exec(dropCtx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)
		_, _ = admin.Exec(dropCtx, "DROP DATABASE IF EXISTS "+ident)
	})

	migDSN := migratorDSN(t, adminDSN, dbName)
	version, err := Migrate(ctx, migDSN)
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	if version != 1 {
		t.Fatalf("версия %d", version)
	}

	checkDB := withDatabase(t, adminDSN, dbName)
	conn, err := pgx.Connect(ctx, checkDB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()

	assertSchema(ctx, t, conn, true)
	var id, slug, name string
	if err := conn.QueryRow(ctx, "SELECT id::text, slug, name FROM organization").Scan(&id, &slug, &name); err != nil {
		t.Fatal(err)
	}
	if id != "00000000-0000-4000-8000-000000000001" || slug != "default" || name != "Default" {
		t.Fatalf("сид организации %s %s %s", id, slug, name)
	}
	assertPrivilege(ctx, t, conn, "daas_analyzer", "organization", "SELECT", true)
	assertPrivilege(ctx, t, conn, "daas_analyzer", "dlq_message", "SELECT", false)
	assertPrivilege(ctx, t, conn, "daas_analyzer", "job", "INSERT", true)
	assertPrivilege(ctx, t, conn, "daas_core", "organization", "DELETE", true)
	var canUpdateName bool
	if err := conn.QueryRow(ctx, `SELECT has_column_privilege('daas_analyzer', 'service', 'name', 'UPDATE')`).Scan(&canUpdateName); err != nil {
		t.Fatal(err)
	}
	if canUpdateName {
		t.Fatal("daas_analyzer не должен обновлять service.name")
	}
	var canUpdateDescription bool
	if err := conn.QueryRow(ctx, `SELECT has_column_privilege('daas_analyzer', 'service', 'description', 'UPDATE')`).Scan(&canUpdateDescription); err != nil {
		t.Fatal(err)
	}
	if !canUpdateDescription {
		t.Fatal("daas_analyzer должен обновлять service.description")
	}

	again, err := Migrate(ctx, migDSN)
	if err != nil {
		t.Fatalf("повторный up: %v", err)
	}
	if again != 1 {
		t.Fatalf("повторная версия %d", again)
	}

	if err := migrateDown(ctx, migDSN); err != nil {
		t.Fatalf("down: %v", err)
	}
	assertSchema(ctx, t, conn, false)

	version, err = Migrate(ctx, migDSN)
	if err != nil {
		t.Fatalf("up после down: %v", err)
	}
	if version != 1 {
		t.Fatalf("версия после повторного up %d", version)
	}
	assertSchema(ctx, t, conn, true)
}

func assertSchema(ctx context.Context, t *testing.T, conn *pgx.Conn, present bool) {
	t.Helper()
	var reg *string
	if err := conn.QueryRow(ctx, `SELECT to_regclass('public.organization')::text`).Scan(&reg); err != nil {
		t.Fatal(err)
	}
	if present && (reg == nil || *reg == "") {
		t.Fatal("таблица organization не создана")
	}
	if !present && reg != nil && *reg != "" {
		t.Fatal("таблица organization осталась после down")
	}
	var migVersion *int
	var dirty *bool
	err := conn.QueryRow(ctx, `SELECT version, dirty FROM schema_migrations`).Scan(&migVersion, &dirty)
	if present {
		if err != nil || migVersion == nil || *migVersion != 1 || dirty == nil || *dirty {
			t.Fatalf("schema_migrations version=%v dirty=%v err=%v", migVersion, dirty, err)
		}
		return
	}
	if err == nil {
		t.Fatal("после down в schema_migrations осталась версия")
	}
}

func assertPrivilege(ctx context.Context, t *testing.T, conn *pgx.Conn, role, table, priv string, want bool) {
	t.Helper()
	var got bool
	err := conn.QueryRow(ctx, `SELECT has_table_privilege($1, $2, $3)`, role, "public."+table, priv).Scan(&got)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("привилегия %s %s %s = %v", role, priv, table, got)
	}
}

func ensureRole(ctx context.Context, t *testing.T, admin *pgx.Conn, name string, login bool) {
	t.Helper()
	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, name).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	ident := pgx.Identifier{name}.Sanitize()
	var query string
	switch {
	case exists && login:
		query = fmt.Sprintf("ALTER ROLE %s LOGIN PASSWORD '%s'", ident, testRolePassword)
	case exists:
		return
	case login:
		query = fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", ident, testRolePassword)
	default:
		query = "CREATE ROLE " + ident
	}
	if err := execRole(ctx, admin, query, login, ident); err != nil {
		t.Fatal(err)
	}
}

func execRole(ctx context.Context, admin *pgx.Conn, query string, login bool, ident string) error {
	alter := fmt.Sprintf("ALTER ROLE %s LOGIN PASSWORD '%s'", ident, testRolePassword)
	var err error
	for attempt := 0; attempt < 8; attempt++ {
		_, err = admin.Exec(ctx, query)
		if err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42710" {
			if !login {
				return nil
			}
			_, err = admin.Exec(ctx, alter)
			if err == nil {
				return nil
			}
		}
		if errors.As(err, &pgErr) && (pgErr.Code == "XX000" || pgErr.Code == "40001" || pgErr.Code == "40P01") {
			time.Sleep(time.Duration(25*(attempt+1)) * time.Millisecond)
			continue
		}
		return err
	}
	return err
}

func migratorDSN(t *testing.T, adminDSN, dbName string) string {
	t.Helper()
	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("daas_migrator", testRolePassword)
	u.Path = "/" + dbName
	q := u.Query()
	if q.Get("sslmode") == "" {
		q.Set("sslmode", "disable")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func withDatabase(t *testing.T, raw, dbName string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + dbName
	return u.String()
}

func redactTestDSN(dsn string, err error) string {
	msg := err.Error()
	u, parseErr := url.Parse(dsn)
	if parseErr != nil || u.User == nil {
		return msg
	}
	if password, ok := u.User.Password(); ok && password != "" {
		msg = strings.ReplaceAll(msg, password, "redacted")
	}
	return msg
}
