package docs_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/t1menar/daas-core/internal/docs"
	"github.com/t1menar/daas-core/internal/platform/httpx"
	"github.com/t1menar/daas-core/internal/platform/postgres"
)

const testRolePassword = "change-me"

var coreDSN string

func TestMain(m *testing.M) {
	admin := os.Getenv("DAAS_TEST_DATABASE_URL")
	if admin == "" {
		os.Exit(m.Run())
	}
	dsn, cleanup, err := bootCore(admin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	coreDSN = dsn
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func TestDBACCore013CurrentBodyAndVersionsNewestFirst(t *testing.T) {
	handler := newDocsHandler(t)
	resetDocs(t)
	shop := insertTenant(t, "shop")
	payments := insertTenant(t, "payments")
	checkout := insertService(t, shop, "checkout")
	billing := insertService(t, payments, "billing")
	empty := insertService(t, shop, "inventory")
	sha := "0123456789abcdef0123456789abcdef01234567"
	hashCurrent := strings.Repeat("a", 64)
	parent := "overview"
	overviewID := insertSection(t, checkout, "overview", "Обзор", currentBody, hashCurrent, nil, 0, &sha)
	setupID := insertSection(t, checkout, "setup", "Установка", "как поставить", strings.Repeat("d", 64), &parent, 0, nil)
	insertSection(t, checkout, "api", "API", "не текущий", strings.Repeat("b", 64), nil, 2, nil)
	insertRef(t, overviewID, "b.go", 10, 12)
	insertRef(t, overviewID, "a.go", 3, 4)
	insertRef(t, overviewID, "a.go", 1, 2)
	insertVersion(t, oldID, overviewID, checkout, "overview", "Обзор", olderBody, strings.Repeat("1", 64), "init", nil, olderAt)
	insertVersion(t, lowID, overviewID, checkout, "overview", "Обзор", tieBody, strings.Repeat("2", 64), "reanalyze", &sha, newerAt)
	insertVersion(t, highID, overviewID, checkout, "overview", "Обзор", currentBody, strings.Repeat("3", 64), "update", &sha, newerAt)
	foreignID := insertSection(t, billing, "overview", "Чужой", foreignBody, strings.Repeat("c", 64), nil, 0, nil)
	insertVersion(t, uuid.MustParse("22222222-2222-4222-8222-222222222222"), foreignID, billing, "overview", "Чужой", foreignBody, strings.Repeat("4", 64), "diagnose", nil, olderAt)

	list := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections", "")
	if list.Code != http.StatusOK {
		t.Fatalf("оглавление %d %s", list.Code, list.Body.Bytes())
	}
	heads := decodeHeads(t, list.Body.Bytes())
	if len(heads) != 3 || heads[0].Slug != "overview" || heads[1].Slug != "setup" || heads[2].Slug != "api" {
		t.Fatalf("порядок %+v", heads)
	}
	if heads[1].ParentSlug == nil || *heads[1].ParentSlug != "overview" || heads[1].Position != 0 {
		t.Fatalf("setup %+v", heads[1])
	}
	if strings.Contains(string(list.Body.Bytes()), currentBody) || strings.Contains(string(list.Body.Bytes()), "body_md") || strings.Contains(string(list.Body.Bytes()), "Чужой") {
		t.Fatalf("оглавление %s", list.Body.Bytes())
	}

	got := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/overview", "")
	if got.Code != http.StatusOK {
		t.Fatalf("раздел %d %s", got.Code, got.Body.Bytes())
	}
	section := decodeSection(t, got.Body.Bytes())
	if section.BodyMD != currentBody || section.BodyHash != hashCurrent || section.Title != "Обзор" {
		t.Fatalf("тело %+v", section)
	}
	if section.CommitSHA == nil || *section.CommitSHA != sha {
		t.Fatalf("sha %+v", section.CommitSHA)
	}
	if len(section.SourceRefs) != 3 || section.SourceRefs[0].Path != "a.go" || section.SourceRefs[0].StartLine != 1 || section.SourceRefs[1].StartLine != 3 || section.SourceRefs[2].Path != "b.go" {
		t.Fatalf("ссылки %+v", section.SourceRefs)
	}
	if strings.Contains(string(got.Body.Bytes()), foreignBody) || strings.Contains(string(got.Body.Bytes()), olderBody) {
		t.Fatalf("чужое или старое тело %s", got.Body.Bytes())
	}

	versions := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/overview/versions", "")
	if versions.Code != http.StatusOK {
		t.Fatalf("версии %d %s", versions.Code, versions.Body.Bytes())
	}
	items := decodeVersions(t, versions.Body.Bytes())
	if len(items) != 3 || items[0].ID != highID.String() || items[0].BodyMD != currentBody || items[0].Source != "update" {
		t.Fatalf("новая %+v", items)
	}
	if items[1].ID != lowID.String() || items[1].BodyMD != tieBody || items[1].Source != "reanalyze" {
		t.Fatalf("равное время %+v", items[1])
	}
	if items[2].ID != oldID.String() || items[2].BodyMD != olderBody || items[2].Source != "init" || items[2].CommitSHA != nil {
		t.Fatalf("старая %+v", items[2])
	}
	assertTime(t, items[0].CreatedAt, newerAt)
	assertTime(t, items[2].CreatedAt, olderAt)
	if strings.Contains(string(versions.Body.Bytes()), foreignBody) {
		t.Fatalf("чужая версия %s", versions.Body.Bytes())
	}

	other := request(handler, http.MethodGet, "/api/v1/services/"+billing.String()+"/sections/overview", "")
	if other.Code != http.StatusOK {
		t.Fatalf("чужой раздел %d %s", other.Code, other.Body.Bytes())
	}
	foreign := decodeSection(t, other.Body.Bytes())
	if foreign.BodyMD != foreignBody || foreign.Title != "Чужой" || len(foreign.SourceRefs) != 0 {
		t.Fatalf("изоляция %+v", foreign)
	}
	foreignVersions := decodeVersions(t, request(handler, http.MethodGet, "/api/v1/services/"+billing.String()+"/sections/overview/versions", "").Body.Bytes())
	if len(foreignVersions) != 1 || foreignVersions[0].BodyMD != foreignBody || foreignVersions[0].Source != "diagnose" {
		t.Fatalf("чужие версии %+v", foreignVersions)
	}

	blank := request(handler, http.MethodGet, "/api/v1/services/"+empty.String()+"/sections", "")
	if blank.Code != http.StatusOK || strings.TrimSpace(string(blank.Body.Bytes())) != `{"items":[]}` {
		t.Fatalf("пустой сервис %d %s", blank.Code, blank.Body.Bytes())
	}
	setup := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/setup", "")
	if setup.Code != http.StatusOK {
		t.Fatalf("setup %d %s", setup.Code, setup.Body.Bytes())
	}
	setupBody := decodeSection(t, setup.Body.Bytes())
	if setupBody.BodyMD != "как поставить" || setupBody.CommitSHA != nil || setupBody.ParentSlug == nil || *setupBody.ParentSlug != "overview" {
		t.Fatalf("setup %+v", setupBody)
	}
	if !strings.Contains(string(setup.Body.Bytes()), `"source_refs":[]`) {
		t.Fatalf("ссылки setup %s", setup.Body.Bytes())
	}
	setupVersions := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/setup/versions", "")
	if setupVersions.Code != http.StatusOK || strings.TrimSpace(string(setupVersions.Body.Bytes())) != `{"items":[]}` {
		t.Fatalf("пустая история %d %s", setupVersions.Code, setupVersions.Body.Bytes())
	}

	execSQL(t, `DELETE FROM doc_section_version WHERE id = $1::uuid`, lowID.String())
	left := decodeVersions(t, request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/overview/versions", "").Body.Bytes())
	if len(left) != 2 || left[0].ID != highID.String() || left[1].ID != oldID.String() {
		t.Fatalf("после удаления снимка %+v", left)
	}

	missing := request(handler, http.MethodGet, "/api/v1/services/"+uuid.NewString()+"/sections/overview", "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("нет сервиса %d %s", missing.Code, missing.Body.Bytes())
	}
	assertErrorCode(t, missing.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	missingVersions := request(handler, http.MethodGet, "/api/v1/services/"+uuid.NewString()+"/sections/overview/versions", "")
	assertErrorCode(t, missingVersions.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	bad := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/BAD", "")
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("slug %d %s", bad.Code, bad.Body.Bytes())
	}
	assertField(t, bad.Body.Bytes(), "slug")

	execSQL(t, `DELETE FROM doc_section WHERE id = $1::uuid`, overviewID.String())
	if countQuery(t, `SELECT count(*) FROM doc_section_version WHERE section_id = $1::uuid`, overviewID.String()) != 0 {
		t.Fatal("версии удалённого раздела остались")
	}
	goneSection := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/overview", "")
	if goneSection.Code != http.StatusNotFound {
		t.Fatalf("раздел удалён %d %s", goneSection.Code, goneSection.Body.Bytes())
	}
	assertErrorCode(t, goneSection.Body.Bytes(), "SECTION_NOT_FOUND", "Раздел не найден")
	goneVersions := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/overview/versions", "")
	assertErrorCode(t, goneVersions.Body.Bytes(), "SECTION_NOT_FOUND", "Раздел не найден")
	if request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+"/sections/setup", "").Code != http.StatusOK {
		t.Fatal("setup пропал вместе с overview")
	}

	execSQL(t, `UPDATE service SET deleted_at = now() WHERE id = $1::uuid`, checkout.String())
	if countQuery(t, `SELECT count(*) FROM doc_section WHERE id = $1::uuid`, setupID.String()) != 1 {
		t.Fatal("раздел удалённого сервиса не должен стираться")
	}
	for _, path := range []string{"/sections", "/sections/setup", "/sections/setup/versions"} {
		rec := request(handler, http.MethodGet, "/api/v1/services/"+checkout.String()+path, "")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("удалённый сервис %s %d %s", path, rec.Code, rec.Body.Bytes())
		}
		assertErrorCode(t, rec.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
		if strings.Contains(string(rec.Body.Bytes()), "как поставить") {
			t.Fatalf("тело удалённого сервиса %s", rec.Body.Bytes())
		}
	}
	if request(handler, http.MethodGet, "/api/v1/services/"+billing.String()+"/sections/overview", "").Code != http.StatusOK {
		t.Fatal("billing задет удалением checkout")
	}

	execSQL(t, `UPDATE tenant SET deleted_at = now() WHERE id = $1::uuid`, payments.String())
	if countQuery(t, `SELECT count(*) FROM service WHERE id = $1::uuid AND deleted_at IS NULL`, billing.String()) != 1 {
		t.Fatal("сервис удалённого тенанта не должен был получить deleted_at")
	}
	hidden := request(handler, http.MethodGet, "/api/v1/services/"+billing.String()+"/sections", "")
	if hidden.Code != http.StatusNotFound {
		t.Fatalf("тенант удалён %d %s", hidden.Code, hidden.Body.Bytes())
	}
	assertErrorCode(t, hidden.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	hiddenSection := request(handler, http.MethodGet, "/api/v1/services/"+billing.String()+"/sections/overview", "")
	assertErrorCode(t, hiddenSection.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	hiddenVersions := request(handler, http.MethodGet, "/api/v1/services/"+billing.String()+"/sections/overview/versions", "")
	assertErrorCode(t, hiddenVersions.Body.Bytes(), "SERVICE_NOT_FOUND", "Сервис не найден")
	if strings.Contains(string(hiddenSection.Body.Bytes()), foreignBody) {
		t.Fatalf("тело удалённого тенанта %s", hiddenSection.Body.Bytes())
	}
	if request(handler, http.MethodGet, "/api/v1/services/"+empty.String()+"/sections", "").Code != http.StatusOK {
		t.Fatal("shop задет удалением payments")
	}
}

func newDocsHandler(t *testing.T) http.Handler {
	t.Helper()
	requireCore(t)
	return httpx.New(httpx.Deps{
		Mount: func(mux *http.ServeMux) {
			docs.Mount(mux, docs.NewService(docs.NewRepo(coreDSN)))
		},
	})
}

func requireCore(t *testing.T) {
	t.Helper()
	if os.Getenv("DAAS_TEST_DATABASE_URL") == "" {
		t.Fatal("DAAS_TEST_DATABASE_URL не задан: нужен PostgreSQL 16")
	}
	if coreDSN == "" {
		t.Fatal("база для тестов не поднята")
	}
}

func resetDocs(t *testing.T) {
	t.Helper()
	execSQL(t, `DELETE FROM service`)
	execSQL(t, `DELETE FROM tenant`)
}

func insertTenant(t *testing.T, name string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	execSQL(t, `
		INSERT INTO tenant (id, org_id, name)
		VALUES ($1::uuid, '00000000-0000-4000-8000-000000000001', $2)
	`, id.String(), name)
	return id
}

func insertService(t *testing.T, tenant uuid.UUID, name string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	execSQL(t, `
		INSERT INTO service (id, tenant_id, name, repo_url)
		VALUES ($1::uuid, $2::uuid, $3, $4)
	`, id.String(), tenant.String(), name, "https://github.com/example/"+name)
	return id
}

func insertSection(t *testing.T, serviceID uuid.UUID, slug, title, body, hash string, parent *string, position int, commit *string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	execSQL(t, `
		INSERT INTO doc_section (id, service_id, slug, title, body_md, body_hash, commit_sha, parent_slug, position)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9)
	`, id.String(), serviceID.String(), slug, title, body, hash, commit, parent, position)
	return id
}

func insertRef(t *testing.T, sectionID uuid.UUID, path string, start, end int) {
	t.Helper()
	execSQL(t, `
		INSERT INTO source_ref (section_id, path, start_line, end_line)
		VALUES ($1::uuid, $2, $3, $4)
	`, sectionID.String(), path, start, end)
}

func insertVersion(t *testing.T, id, sectionID, serviceID uuid.UUID, slug, title, body, hash, source string, commit *string, at time.Time) {
	t.Helper()
	execSQL(t, `
		INSERT INTO doc_section_version (
			id, section_id, service_id, slug, title, body_md, body_hash, commit_sha, source, created_at
		)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9::doc_change_source, $10)
	`, id.String(), sectionID.String(), serviceID.String(), slug, title, body, hash, commit, source, at)
}

func countQuery(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := queryRow(t, query, args...).Scan(&n); err != nil {
		t.Fatal(redactTest(err))
	}
	return n
}

func execSQL(t *testing.T, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := connectCore(ctx, t)
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, query, args...); err != nil {
		t.Fatal(redactTest(err))
	}
}

func queryRow(t *testing.T, query string, args ...any) pgx.Row {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	conn := connectCore(ctx, t)
	t.Cleanup(func() { _ = conn.Close(ctx) })
	return conn.QueryRow(ctx, query, args...)
}

func connectCore(ctx context.Context, t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, coreDSN)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	return conn
}

func bootCore(adminDSN string) (string, func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	defer func() { _ = admin.Close(ctx) }()
	var serverVersion string
	if err := admin.QueryRow(ctx, "SHOW server_version").Scan(&serverVersion); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	if !strings.HasPrefix(serverVersion, "16.") {
		return "", nil, fmt.Errorf("нужен PostgreSQL 16, сейчас %s", serverVersion)
	}
	if err := ensureRole(ctx, admin, "daas_core", true); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	if err := ensureRole(ctx, admin, "daas_analyzer", false); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	if err := ensureRole(ctx, admin, "daas_migrator", true); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	dbName := fmt.Sprintf("daas_docs_%d", time.Now().UnixNano())
	ident := pgx.Identifier{dbName}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident+" OWNER daas_migrator"); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	cleanup := func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer dropCancel()
		dropAdmin, err := pgx.Connect(dropCtx, adminDSN)
		if err != nil {
			return
		}
		defer func() { _ = dropAdmin.Close(dropCtx) }()
		_, _ = dropAdmin.Exec(dropCtx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)
		_, _ = dropAdmin.Exec(dropCtx, "DROP DATABASE IF EXISTS "+ident)
	}
	migDSN := roleDSN(adminDSN, "daas_migrator", dbName)
	if _, err := postgres.Migrate(ctx, migDSN); err != nil {
		cleanup()
		return "", nil, err
	}
	return roleDSN(adminDSN, "daas_core", dbName), cleanup, nil
}

func ensureRole(ctx context.Context, admin *pgx.Conn, name string, login bool) error {
	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, name).Scan(&exists); err != nil {
		return err
	}
	ident := pgx.Identifier{name}.Sanitize()
	var query string
	switch {
	case exists && login:
		query = fmt.Sprintf("ALTER ROLE %s LOGIN PASSWORD '%s'", ident, testRolePassword)
	case exists:
		return nil
	case login:
		query = fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", ident, testRolePassword)
	default:
		query = "CREATE ROLE " + ident
	}
	return execRole(ctx, admin, query, login, ident)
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

func roleDSN(adminDSN, role, dbName string) string {
	parsed, err := url.Parse(adminDSN)
	if err != nil {
		return ""
	}
	parsed.User = url.UserPassword(role, testRolePassword)
	parsed.Path = "/" + dbName
	q := parsed.Query()
	if q.Get("sslmode") == "" {
		q.Set("sslmode", "disable")
	}
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

func redactTest(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	msg = strings.ReplaceAll(msg, coreDSN, "redacted-dsn")
	msg = strings.ReplaceAll(msg, testRolePassword, "redacted")
	return msg
}

func redactDSN(dsn string, err error) error {
	msg := err.Error()
	parsed, parseErr := url.Parse(dsn)
	if parseErr == nil && parsed.User != nil {
		if password, ok := parsed.User.Password(); ok && password != "" {
			msg = strings.ReplaceAll(msg, password, "redacted")
		}
	}
	msg = strings.ReplaceAll(msg, testRolePassword, "redacted")
	return errors.New(msg)
}
