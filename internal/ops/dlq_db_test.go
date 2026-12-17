package ops_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/t1menar/daas-core/internal/ops"
	"github.com/t1menar/daas-core/internal/platform/postgres"
	"github.com/t1menar/daas-core/internal/platform/rabbit"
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

func TestDBACCore047DuplicatePayloadOneRow(t *testing.T) {
	requireDB(t)
	resetDLQ(t)
	jobID := insertJob(t)
	body := []byte(`{"origin_routing_key":"job.index","attempt":5,"error_message":"исчерпаны попытки","message":{"job_id":"` + jobID.String() + `","attempt":5}}`)
	reordered := []byte(`{"message":{"attempt":5,"job_id":"` + jobID.String() + `"},"error_message":"исчерпаны попытки","attempt":5,"origin_routing_key":"job.index"}`)
	canon := `{"attempt":5,"error_message":"исчерпаны попытки","message":{"attempt":5,"job_id":"` + jobID.String() + `"},"origin_routing_key":"job.index"}`
	sum := sha256.Sum256([]byte(canon))
	wantSHA := hex.EncodeToString(sum[:])

	svc := ops.NewService(ops.NewRepo(coreDSN))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := svc.Ingest(ctx, body)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if !first.Created || first.MessageID != wantSHA {
		t.Fatalf("первая запись %+v", first)
	}
	second, err := svc.Ingest(ctx, reordered)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if second.Created || second.MessageID != wantSHA {
		t.Fatalf("повтор %+v", second)
	}
	if countQuery(t, `SELECT count(*) FROM dlq_message`) != 1 {
		t.Fatal("строк dlq_message не одна")
	}
	if countQuery(t, `SELECT count(*) FROM consumer_inbox`) != 1 {
		t.Fatal("строк consumer_inbox не одна")
	}
	var consumer, messageID, queueName, routingKey, errorMessage, status, storedJob string
	var attempts int
	if err := queryRow(t, `
		SELECT i.consumer, i.message_id, d.queue_name, d.routing_key, d.error_message, d.attempts, d.status, d.job_id::text
		FROM consumer_inbox i
		JOIN dlq_message d ON true
	`).Scan(&consumer, &messageID, &queueName, &routingKey, &errorMessage, &attempts, &status, &storedJob); err != nil {
		t.Fatal(redactTest(err))
	}
	if consumer != "dlq-ingest" || messageID != wantSHA {
		t.Fatalf("inbox %s %s", consumer, messageID)
	}
	if queueName != "q.dlq" || routingKey != "job.index" || errorMessage != "исчерпаны попытки" || attempts != 5 || status != "open" || storedJob != jobID.String() {
		t.Fatalf("dlq %s %s %s %d %s %s", queueName, routingKey, errorMessage, attempts, status, storedJob)
	}
}

func TestDBMissingJobStoresNull(t *testing.T) {
	requireDB(t)
	resetDLQ(t)
	missing := uuid.New()
	body := []byte(`{"origin_routing_key":"job.resolve","attempt":2,"error_message":"нет job","message":{"job_id":"` + missing.String() + `"}}`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := ops.NewService(ops.NewRepo(coreDSN)).Ingest(ctx, body)
	if err != nil || !result.Created {
		t.Fatalf("запись %+v %v", result, redactTest(err))
	}
	var jobID *string
	if err := queryRow(t, `SELECT job_id::text FROM dlq_message`).Scan(&jobID); err != nil {
		t.Fatal(redactTest(err))
	}
	if jobID != nil {
		t.Fatalf("job %s", *jobID)
	}
}

func TestDBDifferentPayloadSecondRow(t *testing.T) {
	requireDB(t)
	resetDLQ(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	svc := ops.NewService(ops.NewRepo(coreDSN))
	firstBody := []byte(`{"origin_routing_key":"job.init","attempt":1,"error_message":"один","message":{}}`)
	secondBody := []byte(`{"origin_routing_key":"job.init","attempt":1,"error_message":"два","message":{}}`)
	if _, err := svc.Ingest(ctx, firstBody); err != nil {
		t.Fatal(redactTest(err))
	}
	second, err := svc.Ingest(ctx, secondBody)
	if err != nil || !second.Created {
		t.Fatalf("вторая %+v %v", second, redactTest(err))
	}
	if countQuery(t, `SELECT count(*) FROM dlq_message`) != 2 || countQuery(t, `SELECT count(*) FROM consumer_inbox`) != 2 {
		t.Fatal("разные payload схлопнулись")
	}
}

func TestDBSaveRollsBackInboxOnBadJSON(t *testing.T) {
	requireDB(t)
	resetDLQ(t)
	repo := ops.NewRepo(coreDSN)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := repo.Save(ctx, ops.DLQRow{
		MessageID:    "abc",
		QueueName:    "q.dlq",
		RoutingKey:   "job.index",
		Payload:      []byte(`{`),
		ErrorMessage: "битый",
		Attempts:     1,
	})
	if err == nil {
		t.Fatal("битый json записан")
	}
	if strings.Contains(err.Error(), testRolePassword) || strings.Contains(err.Error(), coreDSN) {
		t.Fatalf("секрет в ошибке %s", redactTest(err))
	}
	if countQuery(t, `SELECT count(*) FROM consumer_inbox`) != 0 || countQuery(t, `SELECT count(*) FROM dlq_message`) != 0 {
		t.Fatal("после отката остались строки")
	}
	created, err := repo.Save(ctx, ops.DLQRow{
		MessageID:    "abc",
		QueueName:    "q.dlq",
		RoutingKey:   "job.index",
		Payload:      []byte(`{"a":1}`),
		ErrorMessage: "ок",
		Attempts:     1,
	})
	if err != nil || !created {
		t.Fatalf("повтор после отката %v %v", created, redactTest(err))
	}
}

func TestRepoSaveHidesPassword(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := ops.NewRepo("postgres://daas_core:super-secret@127.0.0.1:1/daas?sslmode=disable").Save(ctx, ops.DLQRow{
		MessageID:    "abc",
		QueueName:    "q.dlq",
		RoutingKey:   "job.index",
		Payload:      []byte(`{}`),
		ErrorMessage: "сбой",
		Attempts:     1,
	})
	if err == nil || strings.Contains(err.Error(), "super-secret") {
		t.Fatalf("ошибка %v", err)
	}
}

func TestDBACCore047RabbitDeliveryTwice(t *testing.T) {
	requireDB(t)
	rawURL := requireRabbit(t)
	resetDLQ(t)
	prepareDLQ(t, rawURL)
	body := []byte(`{"origin_routing_key":"job.update","attempt":5,"error_message":"повтор доставки","message":{"kind":"update"}}`)
	canon, err := ops.CanonicalJSON(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(canon)
	wantSHA := hex.EncodeToString(sum[:])

	client := rabbit.NewClient(rawURL, time.Second)
	t.Cleanup(func() { _ = client.Close() })
	worker := ops.NewWorker(ops.NewService(ops.NewRepo(coreDSN)), ops.NewRabbitConsumer(client), discardLog())
	worker.SetBackoff(20 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() {
		runErr <- worker.Run(ctx)
	}()
	pubCtx, pubCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer pubCancel()
	for i := 0; i < 2; i++ {
		if err := client.Publish(pubCtx, rabbit.Message{Exchange: "daas.dlx", RoutingKey: "dlq.job", Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if countQuery(t, `SELECT count(*) FROM consumer_inbox WHERE message_id = $1`, wantSHA) == 1 &&
			countQuery(t, `SELECT count(*) FROM dlq_message`) == 1 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if countQuery(t, `SELECT count(*) FROM dlq_message`) != 1 {
		t.Fatal("приёмник создал не одну строку dlq_message")
	}
	if countQuery(t, `SELECT count(*) FROM consumer_inbox WHERE consumer = 'dlq-ingest' AND message_id = $1`, wantSHA) != 1 {
		t.Fatal("inbox не сохранил тот же sha256")
	}
	if depth(t, rawURL, "q.dlq") != 0 {
		t.Fatal("в q.dlq остались сообщения")
	}
	cancel()
	select {
	case err := <-runErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("остановка %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("приёмник не завершился по контексту")
	}
}

func requireDB(t *testing.T) {
	t.Helper()
	if os.Getenv("DAAS_TEST_DATABASE_URL") == "" {
		t.Fatal("DAAS_TEST_DATABASE_URL не задан: нужен PostgreSQL 16")
	}
	if coreDSN == "" {
		t.Fatal("база для тестов не поднята")
	}
}

func requireRabbit(t *testing.T) string {
	t.Helper()
	raw := os.Getenv("DAAS_TEST_RABBITMQ_URL")
	if raw == "" {
		t.Fatal("DAAS_TEST_RABBITMQ_URL не задан: нужен RabbitMQ")
	}
	return raw
}

func resetDLQ(t *testing.T) {
	t.Helper()
	execSQL(t, `DELETE FROM dlq_message`)
	execSQL(t, `DELETE FROM consumer_inbox`)
	execSQL(t, `DELETE FROM outbox`)
	execSQL(t, `DELETE FROM job`)
	execSQL(t, `DELETE FROM service`)
	execSQL(t, `DELETE FROM tenant`)
}

func insertJob(t *testing.T) uuid.UUID {
	t.Helper()
	tenantID := uuid.New()
	serviceID := uuid.New()
	jobID := uuid.New()
	name := "svc" + strings.ReplaceAll(serviceID.String(), "-", "")[:12]
	execSQL(t, `
		INSERT INTO tenant (id, org_id, name)
		VALUES ($1::uuid, '00000000-0000-4000-8000-000000000001', $2)
	`, tenantID.String(), "t-"+name)
	execSQL(t, `
		INSERT INTO service (id, tenant_id, name, repo_url)
		VALUES ($1::uuid, $2::uuid, $3, 'https://github.com/example/checkout')
	`, serviceID.String(), tenantID.String(), name)
	execSQL(t, `
		INSERT INTO job (id, service_id, kind, status, attempt)
		VALUES ($1::uuid, $2::uuid, 'index', 'queued', 1)
	`, jobID.String(), serviceID.String())
	return jobID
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

func prepareDLQ(t *testing.T, rawURL string) {
	t.Helper()
	client := rabbit.NewClient(rawURL, time.Second)
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Declare(ctx); err != nil {
		t.Fatal(err)
	}
	if depth(t, rawURL, "q.dlq") != 0 {
		conn, err := amqp.Dial(rawURL)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		ch, err := conn.Channel()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ch.Close() }()
		if _, err := ch.QueuePurge("q.dlq", false); err != nil {
			t.Fatal(err)
		}
	}
}

func depth(t *testing.T, rawURL, queue string) int {
	t.Helper()
	conn, err := amqp.Dial(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ch, err := conn.Channel()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ch.Close() }()
	q, err := ch.QueueDeclarePassive(queue, true, false, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	return q.Messages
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
	dbName := fmt.Sprintf("daas_dlq_%d", time.Now().UnixNano())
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
