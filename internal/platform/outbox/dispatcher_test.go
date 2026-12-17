package outbox_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/t1menar/daas-core/internal/platform/outbox"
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

func TestDispatchOnceHidesPassword(t *testing.T) {
	var buf bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	dispatcher := outbox.New(
		"postgres://daas_core:super-secret@127.0.0.1:1/daas?sslmode=disable",
		&scriptPub{},
		testLogger(&buf),
	)
	_, err := dispatcher.DispatchOnce(ctx)
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if strings.Contains(err.Error(), "super-secret") || strings.Contains(buf.String(), "super-secret") {
		t.Fatalf("пароль в ошибке или логе: %v %s", err, buf.String())
	}
}

func TestRunStopsOnCancelledContext(t *testing.T) {
	var buf bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dispatcher := outbox.New(
		"postgres://daas_core:super-secret@127.0.0.1:1/daas?sslmode=disable",
		&scriptPub{},
		testLogger(&buf),
	)
	dispatcher.SetInterval(time.Hour)
	start := time.Now()
	err := dispatcher.Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ошибка %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("отменённый контекст не остановил диспетчер")
	}
	if strings.Contains(buf.String(), "super-secret") {
		t.Fatalf("пароль в логе: %s", buf.String())
	}
}

func TestDBACCore027AnalyzerCommitPublishesOne(t *testing.T) {
	requireDB(t)
	resetOutbox(t)
	pub := &scriptPub{}
	dispatcher := newDispatcher(t, pub)
	payload := indexPayload(uuid.NewString(), uuid.NewString())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := connectCore(ctx, t)
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE daas_analyzer"); err != nil {
		t.Fatal(redactTest(err))
	}
	var role string
	if err := tx.QueryRow(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(redactTest(err))
	}
	if role != "daas_analyzer" {
		t.Fatalf("роль %s", role)
	}
	var hidden int64
	if err := tx.QueryRow(ctx, insertBrokerSQL, "daas.jobs", "job.index", nil, uuid.NewString(), payload, time.Now().UTC()).Scan(&hidden); err != nil {
		t.Fatal(redactTest(err))
	}
	openResult, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if openResult.Published != 0 || len(pub.snapshot()) != 0 {
		t.Fatalf("диспетчер увидел незакоммиченную строку %+v", openResult)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(redactTest(err))
	}
	rolled, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if rolled.Published != 0 || len(pub.snapshot()) != 0 {
		t.Fatalf("после отката ушло сообщение %+v", rolled)
	}

	committed, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if _, err := committed.Exec(ctx, "SET LOCAL ROLE daas_analyzer"); err != nil {
		t.Fatal(redactTest(err))
	}
	var id int64
	if err := committed.QueryRow(ctx, insertBrokerSQL, "daas.jobs", "job.index", nil, uuid.NewString(), payload, time.Now().UTC().Add(-time.Second)).Scan(&id); err != nil {
		t.Fatal(redactTest(err))
	}
	if err := committed.Commit(ctx); err != nil {
		t.Fatal(redactTest(err))
	}
	result, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if result.Published != 1 || result.Failed != 0 || result.Retried != 0 {
		t.Fatalf("цикл %+v", result)
	}
	state, attempts, publishedAt := scanOutbox(t, id)
	if state != "published" || attempts != 0 || publishedAt.IsZero() {
		t.Fatalf("строка %s attempts=%d published_at=%s", state, attempts, publishedAt)
	}
	msgs := pub.snapshot()
	if len(msgs) != 1 {
		t.Fatalf("сообщений %d", len(msgs))
	}
	if msgs[0].Exchange != "daas.jobs" || msgs[0].RoutingKey != "job.index" || msgs[0].Expiration != "" {
		t.Fatalf("конверт %+v", msgs[0])
	}
	assertJSONEqual(t, []byte(payload), msgs[0].Body)
	again, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if again.Published != 0 || len(pub.snapshot()) != 1 {
		t.Fatalf("повторная публикация %+v %d", again, len(pub.snapshot()))
	}
}

func TestDBACCore027RabbitOneMessage(t *testing.T) {
	requireDB(t)
	rawURL := requireRabbit(t)
	resetOutbox(t)
	prepareQueue(t, rawURL, "q.index")
	client := rabbit.NewClient(rawURL, time.Second)
	t.Cleanup(func() { _ = client.Close() })
	dispatcher := outbox.New(coreDSN, brokerPublisher{client: client}, discardLog())
	payload := indexPayload(uuid.NewString(), uuid.NewString())
	id := insertBroker(t, "daas.jobs", "job.index", nil, payload, time.Now().Add(-time.Second))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if result.Published != 1 {
		t.Fatalf("цикл %+v", result)
	}
	state, _, publishedAt := scanOutbox(t, id)
	if state != "published" || publishedAt.IsZero() {
		t.Fatalf("строка %s %s", state, publishedAt)
	}
	body, key := getOne(t, rawURL, "q.index")
	if key != "job.index" {
		t.Fatalf("ключ %s", key)
	}
	assertJSONEqual(t, []byte(payload), body)
	if _, ok := getOptional(t, rawURL, "q.index"); ok {
		t.Fatal("в RabbitMQ больше одного сообщения")
	}
}

func TestDBRetryExpirationGoesToBroker(t *testing.T) {
	requireDB(t)
	rawURL := requireRabbit(t)
	resetOutbox(t)
	prepareQueue(t, rawURL, "q.retry")
	client := rabbit.NewClient(rawURL, time.Second)
	t.Cleanup(func() { _ = client.Close() })
	dispatcher := outbox.New(coreDSN, brokerPublisher{client: client}, discardLog())
	expiration := 10000
	payload := `{"job_id":"` + uuid.NewString() + `","service_id":"` + uuid.NewString() + `","tenant_id":"` + uuid.NewString() + `","kind":"init","attempt":2,"trace_id":"trace-retry"}`
	insertBroker(t, "daas.retry", "job.init", &expiration, payload, time.Now().Add(-time.Second))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := dispatcher.DispatchOnce(ctx); err != nil {
		t.Fatal(redactTest(err))
	}
	msg := getDelivery(t, rawURL, "q.retry")
	if msg.RoutingKey != "job.init" || msg.Expiration != "10000" {
		t.Fatalf("ключ %s expiration %s", msg.RoutingKey, msg.Expiration)
	}
	assertJSONEqual(t, []byte(payload), msg.Body)
	if err := msg.Ack(false); err != nil {
		t.Fatal(err)
	}
}

func TestDBSkipsSSEAndFutureRows(t *testing.T) {
	requireDB(t)
	resetOutbox(t)
	pub := &scriptPub{}
	dispatcher := newDispatcher(t, pub)
	insertSSE(t)
	future := insertBroker(t, "daas.jobs", "job.resolve", nil, indexPayload(uuid.NewString(), uuid.NewString()), time.Now().Add(time.Hour))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if result.Published != 0 || len(pub.snapshot()) != 0 {
		t.Fatalf("лишняя публикация %+v", result)
	}
	state, _, _ := scanOutbox(t, future)
	if state != "pending" {
		t.Fatalf("будущая строка %s", state)
	}
	var sseState string
	if err := queryRow(t, `SELECT state FROM outbox WHERE sse_event = 'job.queued'`).Scan(&sseState); err != nil {
		t.Fatal(redactTest(err))
	}
	if sseState != "published" {
		t.Fatalf("sse %s", sseState)
	}
}

func TestDBBatchLimitFifty(t *testing.T) {
	requireDB(t)
	resetOutbox(t)
	pub := &scriptPub{}
	dispatcher := newDispatcher(t, pub)
	var ids []int64
	for i := 0; i < 51; i++ {
		ids = append(ids, insertBroker(t, "daas.jobs", "job.index", nil, indexPayload(uuid.NewString(), uuid.NewString()), time.Now().Add(-time.Second)))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if result.Published != 50 || len(pub.snapshot()) != 50 {
		t.Fatalf("пачка %+v сообщений %d", result, len(pub.snapshot()))
	}
	state, _, _ := scanOutbox(t, ids[len(ids)-1])
	if state != "pending" {
		t.Fatalf("51-я строка %s", state)
	}
	second, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if second.Published != 1 || len(pub.snapshot()) != 51 {
		t.Fatalf("хвост %+v сообщений %d", second, len(pub.snapshot()))
	}
}

func TestDBPublishRetryThenSuccess(t *testing.T) {
	requireDB(t)
	resetOutbox(t)
	var buf bytes.Buffer
	pub := &scriptPub{errN: 2}
	dispatcher := outbox.New(coreDSN, pub, testLogger(&buf))
	id := insertBroker(t, "daas.jobs", "job.index", nil, indexPayload(uuid.NewString(), uuid.NewString()), time.Now().Add(-time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if first.Retried != 1 || first.Published != 0 {
		t.Fatalf("первая попытка %+v", first)
	}
	state, attempts, _ := scanOutbox(t, id)
	if state != "pending" || attempts != 1 {
		t.Fatalf("после первой %s %d", state, attempts)
	}
	second, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if second.Retried != 1 || second.Published != 0 {
		t.Fatalf("вторая попытка %+v", second)
	}
	third, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if third.Published != 1 {
		t.Fatalf("третья попытка %+v", third)
	}
	state, attempts, publishedAt := scanOutbox(t, id)
	if state != "published" || attempts != 2 || publishedAt.IsZero() {
		t.Fatalf("итог %s %d %s", state, attempts, publishedAt)
	}
	if len(pub.snapshot()) != 3 {
		t.Fatalf("вызовов %d", len(pub.snapshot()))
	}
	if strings.Contains(buf.String(), testRolePassword) || strings.Contains(buf.String(), coreDSN) {
		t.Fatalf("секрет в логе: %s", buf.String())
	}
}

func TestDBPublishExhaustionFailsQueuedJob(t *testing.T) {
	requireDB(t)
	resetOutbox(t)
	pub := &scriptPub{errN: 10}
	dispatcher := newDispatcher(t, pub)
	jobID := insertJob(t, "queued")
	id := insertBrokerAggregate(t, "job", jobID, "daas.jobs", "job.index", nil, indexPayload(jobID.String(), uuid.NewString()), time.Now().Add(-time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := 1; i <= 5; i++ {
		result, err := dispatcher.DispatchOnce(ctx)
		if err != nil {
			t.Fatal(redactTest(err))
		}
		if i < 5 {
			if result.Retried != 1 || result.Failed != 0 {
				t.Fatalf("попытка %d %+v", i, result)
			}
			continue
		}
		if result.Failed != 1 || result.Published != 0 {
			t.Fatalf("последняя %+v", result)
		}
	}
	state, attempts, _ := scanOutbox(t, id)
	if state != "failed" || attempts != 5 {
		t.Fatalf("outbox %s %d", state, attempts)
	}
	status, code, attempt := scanJob(t, jobID)
	if status != "failed" || code != "OUTBOX_PUBLISH_FAILED" || attempt != 1 {
		t.Fatalf("job %s %s %d", status, code, attempt)
	}
	if len(pub.snapshot()) != 5 {
		t.Fatalf("вызовов %d", len(pub.snapshot()))
	}
	sixth, err := dispatcher.DispatchOnce(ctx)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	if sixth.Published != 0 && sixth.Retried != 0 && sixth.Failed != 0 {
		t.Fatalf("после исчерпания %+v", sixth)
	}
	if sixth.Failed != 0 || sixth.Retried != 0 || sixth.Published != 0 {
		t.Fatalf("после исчерпания %+v", sixth)
	}
}

func TestDBPublishExhaustionKeepsRunningJob(t *testing.T) {
	requireDB(t)
	resetOutbox(t)
	pub := &scriptPub{errN: 10}
	dispatcher := newDispatcher(t, pub)
	jobID := insertJob(t, "running")
	insertBrokerAggregate(t, "job", jobID, "daas.jobs", "job.index", nil, indexPayload(jobID.String(), uuid.NewString()), time.Now().Add(-time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := 0; i < 5; i++ {
		if _, err := dispatcher.DispatchOnce(ctx); err != nil {
			t.Fatal(redactTest(err))
		}
	}
	status, code, attempt := scanJob(t, jobID)
	if status != "running" || code != "" || attempt != 1 {
		t.Fatalf("job %s %q %d", status, code, attempt)
	}
}

func TestDBSinglePublisherSkipLocked(t *testing.T) {
	requireDB(t)
	resetOutbox(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	pub := &scriptPub{block: release, started: started}
	dispatcher := newDispatcher(t, pub)
	insertBroker(t, "daas.jobs", "job.index", nil, indexPayload(uuid.NewString(), uuid.NewString()), time.Now().Add(-time.Second))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	firstDone := make(chan outbox.Result, 1)
	firstErr := make(chan error, 1)
	go func() {
		result, err := dispatcher.DispatchOnce(ctx)
		firstErr <- err
		firstDone <- result
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("первый цикл не дошёл до публикации")
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel2()
	second, err := dispatcher.DispatchOnce(ctx2)
	if err != nil {
		t.Fatalf("второй цикл ждал блокировку: %v", redactTest(err))
	}
	if second.Published != 0 || second.Retried != 0 || second.Failed != 0 {
		t.Fatalf("второй публикатор забрал строку %+v", second)
	}
	close(release)
	if err := <-firstErr; err != nil {
		t.Fatal(redactTest(err))
	}
	first := <-firstDone
	if first.Published != 1 || len(pub.snapshot()) != 1 {
		t.Fatalf("первый %+v сообщений %d", first, len(pub.snapshot()))
	}
}

func TestDBCancelDuringPublishKeepsPending(t *testing.T) {
	requireDB(t)
	resetOutbox(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	pub := &scriptPub{block: release, started: started}
	dispatcher := newDispatcher(t, pub)
	id := insertBroker(t, "daas.jobs", "job.index", nil, indexPayload(uuid.NewString(), uuid.NewString()), time.Now().Add(-time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := dispatcher.DispatchOnce(ctx)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("публикация не началась")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ошибка %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("отмена не завершила цикл")
	}
	state, attempts, _ := scanOutbox(t, id)
	if state != "pending" || attempts != 0 {
		t.Fatalf("строка %s %d", state, attempts)
	}
}

func TestDBRunWakesOnNotify(t *testing.T) {
	requireDB(t)
	resetOutbox(t)
	pub := &scriptPub{}
	dispatcher := newDispatcher(t, pub)
	dispatcher.SetInterval(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- dispatcher.Run(ctx)
	}()
	waitListen(t)
	id := insertBroker(t, "daas.jobs", "job.update", nil, indexPayload(uuid.NewString(), uuid.NewString()), time.Now().Add(-time.Second))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		state, _, _ := scanOutbox(t, id)
		if state == "published" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	state, _, publishedAt := scanOutbox(t, id)
	if state != "published" || publishedAt.IsZero() || len(pub.snapshot()) != 1 {
		t.Fatalf("notify state=%s сообщений=%d", state, len(pub.snapshot()))
	}
	cancel()
	select {
	case err := <-runErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("остановка %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run не завершился по контексту")
	}
}

func TestDBRunDrainsFullBatchWithoutWaitingHour(t *testing.T) {
	requireDB(t)
	resetOutbox(t)
	pub := &scriptPub{}
	dispatcher := newDispatcher(t, pub)
	dispatcher.SetInterval(time.Hour)
	dispatcher.SetLimit(2)
	for i := 0; i < 3; i++ {
		insertBroker(t, "daas.jobs", "job.index", nil, indexPayload(uuid.NewString(), uuid.NewString()), time.Now().Add(-time.Second))
	}
	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() {
		runErr <- dispatcher.Run(ctx)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(pub.snapshot()) < 3 {
		time.Sleep(20 * time.Millisecond)
	}
	if len(pub.snapshot()) != 3 {
		t.Fatalf("опубликовано %d", len(pub.snapshot()))
	}
	cancel()
	select {
	case err := <-runErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("остановка %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run не завершился")
	}
}

type scriptPub struct {
	mu      sync.Mutex
	msgs    []outbox.Message
	errN    int
	block   chan struct{}
	started chan struct{}
}

func (p *scriptPub) Publish(ctx context.Context, msg outbox.Message) error {
	if p.started != nil {
		select {
		case p.started <- struct{}{}:
		default:
		}
	}
	if p.block != nil {
		select {
		case <-p.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.msgs = append(p.msgs, msg)
	if p.errN > 0 {
		p.errN--
		return errors.New("публикация не удалась")
	}
	return nil
}

func (p *scriptPub) snapshot() []outbox.Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]outbox.Message, len(p.msgs))
	copy(out, p.msgs)
	return out
}

type brokerPublisher struct {
	client *rabbit.Client
}

func (p brokerPublisher) Publish(ctx context.Context, msg outbox.Message) error {
	return p.client.Publish(ctx, rabbit.Message{
		Exchange:   msg.Exchange,
		RoutingKey: msg.RoutingKey,
		Body:       msg.Body,
		Expiration: msg.Expiration,
	})
}

func newDispatcher(t *testing.T, pub outbox.Publisher) *outbox.Dispatcher {
	t.Helper()
	dispatcher := outbox.New(coreDSN, pub, discardLog())
	dispatcher.SetInterval(time.Hour)
	return dispatcher
}

func testLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, nil))
}

func discardLog() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

const insertBrokerSQL = `
INSERT INTO outbox (
	exchange, routing_key, expiration_ms, aggregate_type, aggregate_id, payload, state, available_at
) VALUES (
	$1, $2, $3, 'job', $4::uuid, $5::jsonb, 'pending', $6
) RETURNING id`

func insertBroker(t *testing.T, exchange, key string, expiration *int, payload string, available time.Time) int64 {
	t.Helper()
	return insertBrokerAggregate(t, "job", uuid.New(), exchange, key, expiration, payload, available)
}

func insertBrokerAggregate(t *testing.T, aggregateType string, aggregateID uuid.UUID, exchange, key string, expiration *int, payload string, available time.Time) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := connectCore(ctx, t)
	defer func() { _ = conn.Close(ctx) }()
	var id int64
	query := `
		INSERT INTO outbox (
			exchange, routing_key, expiration_ms, aggregate_type, aggregate_id, payload, state, available_at
		) VALUES (
			$1, $2, $3, $4, $5::uuid, $6::jsonb, 'pending', $7
		) RETURNING id`
	if err := conn.QueryRow(ctx, query, exchange, key, expiration, aggregateType, aggregateID.String(), payload, available.UTC()).Scan(&id); err != nil {
		t.Fatal(redactTest(err))
	}
	return id
}

func insertSSE(t *testing.T) {
	t.Helper()
	execSQL(t, `
		INSERT INTO outbox (sse_event, aggregate_type, aggregate_id, payload, state)
		VALUES ('job.queued', 'job', $1::uuid, '{"job_id":"x","kind":"init"}'::jsonb, 'published')
	`, uuid.NewString())
}

func insertJob(t *testing.T, status string) uuid.UUID {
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
		VALUES ($1::uuid, $2::uuid, 'index', $3, 1)
	`, jobID.String(), serviceID.String(), status)
	return jobID
}

func scanOutbox(t *testing.T, id int64) (string, int, time.Time) {
	t.Helper()
	var state string
	var attempts int
	var publishedAt *time.Time
	if err := queryRow(t, `SELECT state, attempts, published_at FROM outbox WHERE id = $1`, id).Scan(&state, &attempts, &publishedAt); err != nil {
		t.Fatal(redactTest(err))
	}
	if publishedAt == nil {
		return state, attempts, time.Time{}
	}
	return state, attempts, *publishedAt
}

func scanJob(t *testing.T, id uuid.UUID) (string, string, int) {
	t.Helper()
	var status string
	var code *string
	var attempt int
	if err := queryRow(t, `SELECT status, error_code, attempt FROM job WHERE id = $1::uuid`, id.String()).Scan(&status, &code, &attempt); err != nil {
		t.Fatal(redactTest(err))
	}
	if code == nil {
		return status, "", attempt
	}
	return status, *code, attempt
}

func indexPayload(jobID, serviceID string) string {
	return fmt.Sprintf(`{"job_id":"%s","service_id":"%s","attempt":1,"embedding_source":"bge_m3","full_rebuild":false,"upserts":[],"deletes":[],"trace_id":"trace-outbox"}`, jobID, serviceID)
}

func assertJSONEqual(t *testing.T, want, got []byte) {
	t.Helper()
	var left any
	var right any
	if err := json.Unmarshal(want, &left); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got, &right); err != nil {
		t.Fatalf("тело %s: %v", got, err)
	}
	lb, _ := json.Marshal(left)
	rb, _ := json.Marshal(right)
	if string(lb) != string(rb) {
		t.Fatalf("payload %s и %s", lb, rb)
	}
}

func waitListen(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := queryRow(t, `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND query = 'LISTEN outbox'
		`).Scan(&n); err != nil {
			t.Fatal(redactTest(err))
		}
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("LISTEN outbox не появился")
}

func prepareQueue(t *testing.T, rawURL, queue string) {
	t.Helper()
	client := rabbit.NewClient(rawURL, time.Second)
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Declare(ctx); err != nil {
		t.Fatal(err)
	}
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
	if _, err := ch.QueuePurge(queue, false); err != nil {
		t.Fatal(err)
	}
}

func getOne(t *testing.T, rawURL, queue string) ([]byte, string) {
	t.Helper()
	msg := getDelivery(t, rawURL, queue)
	if err := msg.Ack(false); err != nil {
		t.Fatal(err)
	}
	return msg.Body, msg.RoutingKey
}

func getOptional(t *testing.T, rawURL, queue string) (amqp.Delivery, bool) {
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
	msg, ok, err := ch.Get(queue, false)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		if err := msg.Ack(false); err != nil {
			t.Fatal(err)
		}
	}
	return msg, ok
}

func getDelivery(t *testing.T, rawURL, queue string) amqp.Delivery {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := amqp.Dial(rawURL)
		if err != nil {
			t.Fatal(err)
		}
		ch, err := conn.Channel()
		if err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
		msg, ok, err := ch.Get(queue, false)
		if err != nil {
			_ = ch.Close()
			_ = conn.Close()
			t.Fatal(err)
		}
		if ok {
			t.Cleanup(func() {
				_ = ch.Close()
				_ = conn.Close()
			})
			return msg
		}
		_ = ch.Close()
		_ = conn.Close()
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("в очереди %s нет сообщения", queue)
	return amqp.Delivery{}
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

func resetOutbox(t *testing.T) {
	t.Helper()
	execSQL(t, `DELETE FROM dlq_message`)
	execSQL(t, `DELETE FROM consumer_inbox`)
	execSQL(t, `DELETE FROM outbox`)
	execSQL(t, `DELETE FROM job`)
	execSQL(t, `DELETE FROM service`)
	execSQL(t, `DELETE FROM tenant`)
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
	if err := execRole(ctx, admin, "GRANT daas_analyzer TO daas_core", false, "daas_core"); err != nil {
		return "", nil, redactDSN(adminDSN, err)
	}
	dbName := fmt.Sprintf("daas_ob_%d", time.Now().UnixNano())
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
		_, _ = dropAdmin.Exec(dropCtx, "REVOKE daas_analyzer FROM daas_core")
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
