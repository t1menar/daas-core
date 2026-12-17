package resolver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/t1menar/daas-core/internal/graph"
	"github.com/t1menar/daas-core/internal/platform/httpx"
	"github.com/t1menar/daas-core/internal/platform/postgres"
	"github.com/t1menar/daas-core/internal/platform/rabbit"
	"github.com/t1menar/daas-core/internal/resolver"
)

const (
	testRolePassword = "change-me"
	orgID            = "00000000-0000-4000-8000-000000000001"
)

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

func TestDBACCore033OwnAlias(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedAliases(t)
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, target_alias, direction)
		VALUES ($1::uuid, $2::uuid, 'http', 'sync', 'low', 'pay-api', 'out')
	`, ids.linkPay, ids.inventory)
	runJob(t, ids.inventory)
	target := textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, ids.linkPay)
	if target != ids.checkout {
		t.Fatalf("цель %s", target)
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE kind = 'stub' AND ambiguous`) != 0 {
		t.Fatal("появился ambiguous")
	}
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, ids.linkPay) == ids.billing {
		t.Fatal("целью стал billing")
	}
}

func TestDBACCore034AmbiguousAlias(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedAliases(t)
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, target_alias, direction)
		VALUES ($1::uuid, $2::uuid, 'http', 'sync', 'high', 'ledger', 'out')
	`, ids.linkLedger, ids.inventory)
	runJob(t, ids.inventory)
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, ids.linkLedger) != "" {
		t.Fatal("цель выбрана")
	}
	if textQuery(t, `SELECT confidence::text FROM integration WHERE id = $1::uuid`, ids.linkLedger) != "medium" {
		t.Fatal("уверенность не medium")
	}
	stubID := textQuery(t, `SELECT id::text FROM graph_node WHERE kind = 'stub' AND stub_key = 'alias:ledger' AND ambiguous AND label = 'неоднозначно'`)
	if stubID == "" {
		t.Fatal("нет заглушки alias:ledger")
	}
	candidates := textList(t, `
		SELECT service_id::text FROM graph_node_candidate
		WHERE node_id = $1::uuid ORDER BY service_id
	`, stubID)
	if !sameOrdered(candidates, []string{ids.billing, ids.reporter}) {
		t.Fatalf("кандидаты %+v", candidates)
	}
	execSQL(t, `UPDATE graph_node SET stale = true WHERE id = $1::uuid`, stubID)
	runJob(t, ids.inventory)
	if !boolQuery(t, `SELECT stale FROM graph_node WHERE id = $1::uuid`, stubID) {
		t.Fatal("повтор резолва сбросил stale")
	}
	handler := newHandler(t)
	rec := request(handler, http.MethodGet, "/api/v1/ops/stubs", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("список %d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Items []struct {
			StubKey    *string `json:"stub_key"`
			Foreign    bool    `json:"foreign"`
			Stale      bool    `json:"stale"`
			Ambiguous  bool    `json:"ambiguous"`
			Label      string  `json:"label"`
			Candidates []struct {
				ServiceID string `json:"service_id"`
			} `json:"candidates"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].StubKey == nil || *list.Items[0].StubKey != "alias:ledger" || !list.Items[0].Ambiguous || !list.Items[0].Stale || list.Items[0].Foreign {
		t.Fatalf("список %+v", list.Items)
	}
	if len(list.Items[0].Candidates) != 2 {
		t.Fatalf("кандидаты списка %+v", list.Items[0].Candidates)
	}
	gotCandidates := []string{list.Items[0].Candidates[0].ServiceID, list.Items[0].Candidates[1].ServiceID}
	if !sameOrdered(gotCandidates, []string{ids.billing, ids.reporter}) {
		t.Fatalf("кандидаты списка %+v", list.Items[0].Candidates)
	}
	graphRec := request(handler, http.MethodGet, "/api/v1/graph?tenant_id="+ids.shop, "")
	if graphRec.Code != http.StatusOK {
		t.Fatalf("граф %d %s", graphRec.Code, graphRec.Body.String())
	}
	var view struct {
		Nodes []struct {
			ID        string  `json:"id"`
			Foreign   bool    `json:"foreign"`
			Stale     bool    `json:"stale"`
			Ambiguous bool    `json:"ambiguous"`
			StubKey   *string `json:"stub_key"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(graphRec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, node := range view.Nodes {
		if node.StubKey != nil && *node.StubKey == "alias:ledger" {
			found = node.Foreign && node.Stale && node.Ambiguous
		}
	}
	if !found {
		t.Fatalf("граф не показал чужую stale заглушку %+v", view.Nodes)
	}
}

func TestDBACCore035ForeignAlias(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedAliases(t)
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, target_alias, direction)
		VALUES ($1::uuid, $2::uuid, 'http', 'sync', 'low', 'fraud-api', 'out')
	`, ids.linkFraud, ids.inventory)
	runJob(t, ids.inventory)
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, ids.linkFraud) != ids.billing {
		t.Fatal("цель не billing")
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE kind = 'stub' AND ambiguous`) != 0 {
		t.Fatal("есть ambiguous")
	}
	if countQuery(t, `SELECT count(*) FROM graph_node_candidate`) != 0 {
		t.Fatal("список кандидатов не пуст")
	}
}

func TestDBACCore037FingerprintScope(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedTrio(t)
	execSQL(t, `INSERT INTO fingerprint (service_id, kind, value) VALUES ($1::uuid, 'http_host', 'shared:8080')`, ids.billing)
	execSQL(t, `INSERT INTO fingerprint (service_id, kind, value) VALUES ($1::uuid, 'http_host', 'shared:8080')`, ids.reporter)
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, fingerprint, direction)
		VALUES ($1::uuid, $2::uuid, 'http', 'sync', 'high', 'shared:8080', 'out')
	`, ids.linkHost, ids.inventory)
	runJob(t, ids.inventory)
	if textQuery(t, `SELECT confidence::text FROM integration WHERE id = $1::uuid`, ids.linkHost) != "medium" {
		t.Fatal("уверенность не medium")
	}
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, ids.linkHost) != "" {
		t.Fatal("цель выбрана")
	}
	stubKey := textQuery(t, `SELECT stub_key FROM graph_node WHERE kind = 'stub' AND ambiguous`)
	if stubKey != "fingerprint:http_host:shared:8080" {
		t.Fatalf("ключ %s", stubKey)
	}
	if countQuery(t, `SELECT count(*) FROM graph_node_candidate`) != 2 {
		t.Fatal("кандидатов не два")
	}
	execSQL(t, `INSERT INTO fingerprint (service_id, kind, value) VALUES ($1::uuid, 'http_host', 'shared:8080')`, ids.checkout)
	runJob(t, ids.inventory)
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, ids.linkHost) != ids.checkout {
		t.Fatal("свой тенант не победил")
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE kind = 'stub' AND ambiguous`) != 0 {
		t.Fatal("ambiguous остался")
	}
}

func TestDBACCore025StubReplaced(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedTrio(t)
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, fingerprint, direction)
		VALUES ($1::uuid, $2::uuid, 'http', 'sync', 'low', 'shared:8080', 'out')
	`, ids.linkHost, ids.inventory)
	runJob(t, ids.inventory)
	if textQuery(t, `SELECT stub_key FROM graph_node WHERE kind = 'stub'`) != "http_host:shared:8080" {
		t.Fatal("заглушка не создана")
	}
	execSQL(t, `INSERT INTO fingerprint (service_id, kind, value) VALUES ($1::uuid, 'http_host', 'shared:8080')`, ids.billing)
	execSQL(t, `DELETE FROM graph_node WHERE service_id = $1::uuid AND kind = 'service'`, ids.billing)
	runJob(t, ids.billing)
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE service_id = $1::uuid AND kind = 'service'`, ids.billing) != 1 {
		t.Fatal("узел сервиса не создан")
	}
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, ids.linkHost) != ids.billing {
		t.Fatal("заглушка не заменена")
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE kind = 'stub'`) != 0 {
		t.Fatal("заглушка осталась")
	}
	if countQuery(t, `
		SELECT count(*) FROM outbox
		WHERE sse_event = 'resolver.stub.replaced' AND state = 'published'
		  AND routing_key IS NULL AND exchange IS NULL
		  AND payload->>'stub_key' = 'http_host:shared:8080'
		  AND payload->>'service_id' = $1
	`, ids.billing) != 1 {
		t.Fatal("нет SSE resolver.stub.replaced")
	}
}

func TestDBACCore023LinkOneStub(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedTrio(t)
	stubA := uuid.NewString()
	stubB := uuid.NewString()
	linkA := uuid.NewString()
	linkB := uuid.NewString()
	execSQL(t, `
		INSERT INTO graph_node (id, kind, label, stub_key, ambiguous)
		VALUES ($1::uuid, 'stub', 'не инициализирован', 'http_host:one:8080', false)
	`, stubA)
	execSQL(t, `
		INSERT INTO graph_node (id, kind, label, stub_key, ambiguous)
		VALUES ($1::uuid, 'stub', 'не инициализирован', 'http_host:two:8080', false)
	`, stubB)
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, target_node_id, kind, sync_mode, confidence, fingerprint, direction, peer_confirmed)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'http', 'sync', 'high', 'one:8080', 'out', false)
	`, linkA, ids.inventory, stubA)
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, target_node_id, kind, sync_mode, confidence, fingerprint, direction)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'http', 'sync', 'low', 'two:8080', 'out')
	`, linkB, ids.inventory, stubB)
	handler := newHandler(t)
	rec := request(handler, http.MethodPost, "/api/v1/ops/stubs/"+stubA+"/link", `{"service_id":"`+ids.billing+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Linked int `json:"linked"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Linked != 1 {
		t.Fatalf("linked %d", body.Linked)
	}
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, linkA) != ids.billing {
		t.Fatal("первая интеграция не перенаправлена")
	}
	if textQuery(t, `SELECT confidence::text FROM integration WHERE id = $1::uuid`, linkA) != "high" {
		t.Fatal("уверенность изменилась")
	}
	if boolQuery(t, `SELECT peer_confirmed FROM integration WHERE id = $1::uuid`, linkA) {
		t.Fatal("peer_confirmed включился")
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE id = $1::uuid`, stubA) != 0 {
		t.Fatal("первая заглушка осталась")
	}
	if textQuery(t, `SELECT COALESCE(target_node_id::text, '') FROM integration WHERE id = $1::uuid`, linkB) != stubB {
		t.Fatal("вторая интеграция сдвинулась")
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE id = $1::uuid AND stub_key = 'http_host:two:8080'`, stubB) != 1 {
		t.Fatal("вторая заглушка пропала")
	}
	missing := request(handler, http.MethodPost, "/api/v1/ops/stubs/"+uuid.NewString()+"/link", `{"service_id":"`+ids.billing+`"}`)
	assertCode(t, missing, http.StatusNotFound, "STUB_NOT_FOUND")
	gone := request(handler, http.MethodPost, "/api/v1/ops/stubs/"+stubB+"/link", `{"service_id":"`+uuid.NewString()+`"}`)
	assertCode(t, gone, http.StatusNotFound, "SERVICE_NOT_FOUND")
	bad := request(handler, http.MethodPost, "/api/v1/ops/stubs/"+stubB+"/link", `{"service_id":"nope"}`)
	assertCode(t, bad, http.StatusBadRequest, "VALIDATION_ERROR")
}

func TestDBACCore064BrokerFanout(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedBroker(t, true)
	runJob(t, ids.inventory)
	targets := textList(t, `
		SELECT target_service_id::text FROM integration
		WHERE source_service_id = $1::uuid AND kind = 'broker' AND direction = 'out' AND active
		ORDER BY target_service_id
	`, ids.inventory)
	if !sameOrdered(targets, []string{ids.billing, ids.notifier}) {
		t.Fatalf("цели %+v", targets)
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE kind = 'stub' AND ambiguous`) != 0 {
		t.Fatal("fan-out стал ambiguous")
	}
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, ids.linkIn) != "" {
		t.Fatal("consumer смотрит на producer")
	}
}

func TestDBACCore065InventoryFirst(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedBroker(t, false)
	execSQL(t, `DELETE FROM integration WHERE id = $1::uuid`, ids.linkIn)
	runJob(t, ids.inventory)
	if textQuery(t, `SELECT stub_key FROM graph_node WHERE kind = 'stub'`) != "topic:stock.reserved" {
		t.Fatal("нет заглушки топика")
	}
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, fingerprint, broker_protocol, direction)
		VALUES ($1::uuid, $2::uuid, 'broker', 'async', 'low', 'stock.reserved', 'rabbitmq', 'in')
	`, ids.linkIn, ids.billing)
	runJob(t, ids.billing)
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE source_service_id = $1::uuid AND direction = 'out' AND active`, ids.inventory) != ids.billing {
		t.Fatal("ребро не от inventory к billing")
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE stub_key = 'topic:stock.reserved'`) != 0 {
		t.Fatal("заглушка не снята")
	}
	if countQuery(t, `
		SELECT count(*) FROM outbox
		WHERE sse_event = 'resolver.stub.replaced' AND payload->>'stub_key' = 'topic:stock.reserved'
		  AND payload->>'service_id' = $1
	`, ids.billing) != 1 {
		t.Fatal("нет SSE")
	}
	runJob(t, ids.billing)
	if countQuery(t, `
		SELECT count(*) FROM integration
		WHERE source_service_id = $1::uuid AND target_service_id = $2::uuid AND kind = 'broker' AND active
	`, ids.inventory, ids.billing) != 1 {
		t.Fatal("повтор создал второе ребро")
	}
}

func TestDBACCore066BillingFirst(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedBroker(t, false)
	execSQL(t, `DELETE FROM integration WHERE id = $1::uuid`, ids.linkOut)
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE stub_key = 'topic:stock.reserved'`) != 0 {
		t.Fatal("заглушка уже есть")
	}
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, fingerprint, broker_protocol, direction)
		VALUES ($1::uuid, $2::uuid, 'broker', 'async', 'low', 'stock.reserved', 'rabbitmq', 'out')
	`, ids.linkOut, ids.inventory)
	runJob(t, ids.inventory)
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, ids.linkOut) != ids.billing {
		t.Fatal("ребро не построено")
	}
	runJob(t, ids.inventory)
	if countQuery(t, `
		SELECT count(*) FROM integration
		WHERE source_service_id = $1::uuid AND target_service_id = $2::uuid AND kind = 'broker' AND fingerprint = 'stock.reserved' AND active
	`, ids.inventory, ids.billing) != 1 {
		t.Fatal("повтор создал второе ребро")
	}
}

func TestDBACCore067SecondConsumer(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedBroker(t, false)
	runJob(t, ids.inventory)
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE kind = 'stub'`) != 0 {
		t.Fatal("заглушка не снята")
	}
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, fingerprint, broker_protocol, direction)
		VALUES ($1::uuid, $2::uuid, 'broker', 'async', 'low', 'stock.reserved', 'rabbitmq', 'in')
	`, ids.linkIn2, ids.notifier)
	runJob(t, ids.notifier)
	targets := textList(t, `
		SELECT target_service_id::text FROM integration
		WHERE source_service_id = $1::uuid AND kind = 'broker' AND direction = 'out' AND active
		ORDER BY target_service_id
	`, ids.inventory)
	if !sameOrdered(targets, []string{ids.billing, ids.notifier}) {
		t.Fatalf("цели %+v", targets)
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE ambiguous`) != 0 {
		t.Fatal("появился ambiguous")
	}
	runJob(t, ids.notifier)
	if countQuery(t, `
		SELECT count(*) FROM integration
		WHERE source_service_id = $1::uuid AND target_service_id = $2::uuid AND kind = 'broker' AND active
	`, ids.inventory, ids.billing) != 1 {
		t.Fatal("ребро на billing задублировалось")
	}
}

func TestDBRerunRequestedRunsAgain(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedTrio(t)
	execSQL(t, `INSERT INTO fingerprint (service_id, kind, value) VALUES ($1::uuid, 'http_host', 'shared:8080')`, ids.billing)
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, fingerprint, direction)
		VALUES ($1::uuid, $2::uuid, 'http', 'sync', 'low', 'shared:8080', 'out')
	`, ids.linkHost, ids.inventory)
	jobID := uuid.NewString()
	execSQL(t, `
		INSERT INTO job (id, service_id, kind, status, attempt, rerun_requested)
		VALUES ($1::uuid, $2::uuid, 'resolve', 'queued', 1, true)
	`, jobID, ids.inventory)
	svc := resolver.NewService(resolver.NewRepo(coreDSN))
	if err := svc.Run(context.Background(), resolver.Message{
		JobID: uuid.MustParse(jobID), ServiceID: uuid.MustParse(ids.inventory), Attempt: 1, TraceID: "trace-rerun",
	}); err != nil {
		t.Fatal(redactTest(err))
	}
	if textQuery(t, `SELECT status::text FROM job WHERE id = $1::uuid`, jobID) != "succeeded" {
		t.Fatal("job не succeeded")
	}
	if boolQuery(t, `SELECT rerun_requested FROM job WHERE id = $1::uuid`, jobID) {
		t.Fatal("флаг не сброшен")
	}
	if countQuery(t, `SELECT count(*) FROM outbox WHERE sse_event = 'resolver.stub.replaced'`) != 0 {
		t.Fatal("повтор прохода записал лишнее событие")
	}
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, ids.linkHost) != ids.billing {
		t.Fatal("цель не проставлена")
	}
}

func TestDBHeartbeat(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedTrio(t)
	jobID := uuid.NewString()
	execSQL(t, `
		INSERT INTO job (id, service_id, kind, status, attempt)
		VALUES ($1::uuid, $2::uuid, 'resolve', 'running', 1)
	`, jobID, ids.inventory)
	svc := resolver.NewService(resolver.NewRepo(coreDSN))
	if err := svc.Heartbeat(context.Background(), uuid.MustParse(jobID)); err != nil {
		t.Fatal(redactTest(err))
	}
	if countQuery(t, `SELECT count(*) FROM job WHERE id = $1::uuid AND heartbeat_at IS NOT NULL`, jobID) != 1 {
		t.Fatal("heartbeat пуст")
	}
	if _, err := svc.List(context.Background()); err != nil {
		t.Fatal(redactTest(err))
	}
}

func TestDBClaimSkipsCancelledAndWrongAttempt(t *testing.T) {
	requireDB(t)
	resetResolver(t)
	ids := seedTrio(t)
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, fingerprint, direction)
		VALUES ($1::uuid, $2::uuid, 'http', 'sync', 'low', 'shared:8080', 'out')
	`, ids.linkHost, ids.inventory)
	cancelled := uuid.NewString()
	execSQL(t, `
		INSERT INTO job (id, service_id, kind, status, attempt)
		VALUES ($1::uuid, $2::uuid, 'resolve', 'cancelled', 1)
	`, cancelled, ids.inventory)
	svc := resolver.NewService(resolver.NewRepo(coreDSN))
	if err := svc.Run(context.Background(), resolver.Message{
		JobID: uuid.MustParse(cancelled), ServiceID: uuid.MustParse(ids.inventory), Attempt: 1, TraceID: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if textQuery(t, `SELECT status::text FROM job WHERE id = $1::uuid`, cancelled) != "cancelled" {
		t.Fatal("cancelled изменён")
	}
	if countQuery(t, `SELECT count(*) FROM graph_node WHERE kind = 'stub'`) != 0 {
		t.Fatal("пропущенный job создал заглушку")
	}
	queued := uuid.NewString()
	execSQL(t, `
		INSERT INTO job (id, service_id, kind, status, attempt)
		VALUES ($1::uuid, $2::uuid, 'resolve', 'queued', 1)
	`, queued, ids.inventory)
	if err := svc.Run(context.Background(), resolver.Message{
		JobID: uuid.MustParse(queued), ServiceID: uuid.MustParse(ids.inventory), Attempt: 2, TraceID: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if textQuery(t, `SELECT status::text FROM job WHERE id = $1::uuid`, queued) != "queued" {
		t.Fatal("чужая попытка забрала job")
	}
}

func TestDBRabbitResolve(t *testing.T) {
	requireDB(t)
	rawURL := requireRabbit(t)
	resetResolver(t)
	prepareQueue(t, rawURL)
	ids := seedTrio(t)
	execSQL(t, `INSERT INTO fingerprint (service_id, kind, value) VALUES ($1::uuid, 'http_host', 'shared:8080')`, ids.billing)
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, fingerprint, direction)
		VALUES ($1::uuid, $2::uuid, 'http', 'sync', 'low', 'shared:8080', 'out')
	`, ids.linkHost, ids.inventory)
	jobID := uuid.NewString()
	execSQL(t, `
		INSERT INTO job (id, service_id, kind, status, attempt)
		VALUES ($1::uuid, $2::uuid, 'resolve', 'queued', 1)
	`, jobID, ids.inventory)
	body := []byte(`{"job_id":"` + jobID + `","service_id":"` + ids.inventory + `","attempt":1,"trace_id":"trace-rabbit"}`)
	client := rabbit.NewClient(rawURL, time.Second)
	t.Cleanup(func() { _ = client.Close() })
	worker := resolver.NewWorker(resolver.NewService(resolver.NewRepo(coreDSN)), resolver.NewRabbitConsumer(client), discardLog())
	worker.SetBackoff(20 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() {
		runErr <- worker.Run(ctx)
	}()
	pubCtx, pubCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer pubCancel()
	if err := client.Publish(pubCtx, rabbit.Message{Exchange: "daas.jobs", RoutingKey: "job.resolve", Body: body}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if textQuery(t, `SELECT status::text FROM job WHERE id = $1::uuid`, jobID) == "succeeded" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if textQuery(t, `SELECT status::text FROM job WHERE id = $1::uuid`, jobID) != "succeeded" {
		t.Fatal("воркер не завершил job")
	}
	if textQuery(t, `SELECT COALESCE(target_service_id::text, '') FROM integration WHERE id = $1::uuid`, ids.linkHost) != ids.billing {
		t.Fatal("очередь не заменила цель")
	}
	if countQuery(t, `SELECT count(*) FROM job WHERE id = $1::uuid AND heartbeat_at IS NOT NULL`, jobID) != 1 {
		t.Fatal("heartbeat не записан")
	}
	cancel()
	select {
	case err := <-runErr:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("остановка %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("воркер не остановился")
	}
}

type aliasIDs struct {
	shop, payments, audit          string
	checkout, inventory, billing   string
	reporter, notifier             string
	linkPay, linkFraud, linkLedger string
	linkHost, linkOut, linkIn      string
	linkIn2                        string
}

func seedAliases(t *testing.T) aliasIDs {
	t.Helper()
	ids := aliasIDs{
		shop: uuid.NewString(), payments: uuid.NewString(), audit: uuid.NewString(),
		checkout: uuid.NewString(), inventory: uuid.NewString(), billing: uuid.NewString(), reporter: uuid.NewString(),
		linkPay: uuid.NewString(), linkFraud: uuid.NewString(), linkLedger: uuid.NewString(), linkHost: uuid.NewString(),
	}
	insertTenant(t, ids.shop, "shop")
	insertTenant(t, ids.payments, "payments")
	insertTenant(t, ids.audit, "audit")
	insertService(t, ids.checkout, ids.shop, "checkout")
	insertService(t, ids.inventory, ids.shop, "inventory")
	insertService(t, ids.billing, ids.payments, "billing")
	insertService(t, ids.reporter, ids.audit, "reporter")
	insertAlias(t, ids.checkout, ids.shop, "pay-api")
	insertAlias(t, ids.inventory, ids.shop, "inventory")
	insertAlias(t, ids.billing, ids.payments, "pay-api")
	insertAlias(t, ids.billing, ids.payments, "fraud-api")
	insertAlias(t, ids.billing, ids.payments, "ledger")
	insertAlias(t, ids.reporter, ids.audit, "ledger")
	insertServiceNode(t, ids.checkout, ids.shop, "checkout")
	insertServiceNode(t, ids.inventory, ids.shop, "inventory")
	insertServiceNode(t, ids.billing, ids.payments, "billing")
	insertServiceNode(t, ids.reporter, ids.audit, "reporter")
	return ids
}

func seedTrio(t *testing.T) aliasIDs {
	t.Helper()
	ids := aliasIDs{
		shop: uuid.NewString(), payments: uuid.NewString(), audit: uuid.NewString(),
		checkout: uuid.NewString(), inventory: uuid.NewString(), billing: uuid.NewString(), reporter: uuid.NewString(),
		linkHost: uuid.NewString(),
	}
	insertTenant(t, ids.shop, "shop")
	insertTenant(t, ids.payments, "payments")
	insertTenant(t, ids.audit, "audit")
	insertService(t, ids.checkout, ids.shop, "checkout")
	insertService(t, ids.inventory, ids.shop, "inventory")
	insertService(t, ids.billing, ids.payments, "billing")
	insertService(t, ids.reporter, ids.audit, "reporter")
	insertServiceNode(t, ids.checkout, ids.shop, "checkout")
	insertServiceNode(t, ids.inventory, ids.shop, "inventory")
	insertServiceNode(t, ids.billing, ids.payments, "billing")
	insertServiceNode(t, ids.reporter, ids.audit, "reporter")
	return ids
}

func seedBroker(t *testing.T, extra bool) aliasIDs {
	t.Helper()
	ids := seedTrio(t)
	ids.notifier = uuid.NewString()
	ids.linkOut = uuid.NewString()
	ids.linkIn = uuid.NewString()
	ids.linkIn2 = uuid.NewString()
	if extra {
		insertService(t, ids.notifier, ids.payments, "notifier")
		insertServiceNode(t, ids.notifier, ids.payments, "notifier")
	} else {
		insertService(t, ids.notifier, ids.audit, "notifier")
		insertServiceNode(t, ids.notifier, ids.audit, "notifier")
	}
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, fingerprint, broker_protocol, direction)
		VALUES ($1::uuid, $2::uuid, 'broker', 'async', 'low', 'stock.reserved', 'rabbitmq', 'out')
	`, ids.linkOut, ids.inventory)
	execSQL(t, `
		INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, fingerprint, broker_protocol, direction)
		VALUES ($1::uuid, $2::uuid, 'broker', 'async', 'low', 'stock.reserved', 'rabbitmq', 'in')
	`, ids.linkIn, ids.billing)
	if extra {
		execSQL(t, `
			INSERT INTO integration (id, source_service_id, kind, sync_mode, confidence, fingerprint, broker_protocol, direction)
			VALUES ($1::uuid, $2::uuid, 'broker', 'async', 'low', 'stock.reserved', 'rabbitmq', 'in')
		`, ids.linkIn2, ids.notifier)
	}
	return ids
}

func sameOrdered(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	expected := append([]string{}, want...)
	sort.Strings(expected)
	for i := range got {
		if got[i] != expected[i] {
			return false
		}
	}
	return true
}

func runJob(t *testing.T, serviceID string) {
	t.Helper()
	jobID := uuid.New()
	execSQL(t, `
		INSERT INTO job (id, service_id, kind, status, attempt)
		VALUES ($1::uuid, $2::uuid, 'resolve', 'queued', 1)
	`, jobID.String(), serviceID)
	svc := resolver.NewService(resolver.NewRepo(coreDSN))
	if err := svc.Run(context.Background(), resolver.Message{
		JobID: jobID, ServiceID: uuid.MustParse(serviceID), Attempt: 1, TraceID: "trace-ac",
	}); err != nil {
		t.Fatal(redactTest(err))
	}
	status := textQuery(t, `SELECT status::text FROM job WHERE id = $1::uuid`, jobID.String())
	if status != "succeeded" {
		t.Fatalf("статус %s", status)
	}
}

func newHandler(t *testing.T) http.Handler {
	t.Helper()
	requireDB(t)
	return httpx.New(httpx.Deps{
		Mount: func(mux *http.ServeMux) {
			resolver.Mount(mux, resolver.NewService(resolver.NewRepo(coreDSN)))
			graph.Mount(mux, graph.NewService(graph.NewRepo(coreDSN), 3))
		},
	})
}

func request(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("код %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != code {
		t.Fatalf("код ошибки %s", body.Error.Code)
	}
}

func insertTenant(t *testing.T, id, name string) {
	t.Helper()
	execSQL(t, `INSERT INTO tenant (id, org_id, name) VALUES ($1::uuid, $2::uuid, $3)`, id, orgID, name)
}

func insertService(t *testing.T, id, tenant, name string) {
	t.Helper()
	execSQL(t, `
		INSERT INTO service (id, tenant_id, name, repo_url)
		VALUES ($1::uuid, $2::uuid, $3, 'https://github.com/example/checkout')
	`, id, tenant, name)
}

func insertAlias(t *testing.T, serviceID, tenantID, alias string) {
	t.Helper()
	execSQL(t, `INSERT INTO service_alias (service_id, tenant_id, alias) VALUES ($1::uuid, $2::uuid, $3)`, serviceID, tenantID, alias)
}

func insertServiceNode(t *testing.T, serviceID, tenantID, label string) {
	t.Helper()
	execSQL(t, `
		INSERT INTO graph_node (id, kind, service_id, tenant_id, label)
		VALUES ($1::uuid, 'service', $2::uuid, $3::uuid, $4)
	`, uuid.NewString(), serviceID, tenantID, label)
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

func resetResolver(t *testing.T) {
	t.Helper()
	execSQL(t, `DELETE FROM outbox`)
	execSQL(t, `DELETE FROM graph_node_candidate`)
	execSQL(t, `DELETE FROM integration`)
	execSQL(t, `DELETE FROM graph_node`)
	execSQL(t, `DELETE FROM fingerprint`)
	execSQL(t, `DELETE FROM service_alias`)
	execSQL(t, `DELETE FROM job`)
	execSQL(t, `DELETE FROM service`)
	execSQL(t, `DELETE FROM tenant`)
}

func execSQL(t *testing.T, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, coreDSN)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, query, args...); err != nil {
		t.Fatal(redactTest(err))
	}
}

func textQuery(t *testing.T, query string, args ...any) string {
	t.Helper()
	var value string
	if err := queryRow(t, query, args...).Scan(&value); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ""
		}
		t.Fatal(redactTest(err))
	}
	return value
}

func textList(t *testing.T, query string, args ...any) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, coreDSN)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, query, args...)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(redactTest(err))
		}
		out = append(out, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(redactTest(err))
	}
	return out
}

func countQuery(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := queryRow(t, query, args...).Scan(&n); err != nil {
		t.Fatal(redactTest(err))
	}
	return n
}

func boolQuery(t *testing.T, query string, args ...any) bool {
	t.Helper()
	var value bool
	if err := queryRow(t, query, args...).Scan(&value); err != nil {
		t.Fatal(redactTest(err))
	}
	return value
}

func queryRow(t *testing.T, query string, args ...any) pgx.Row {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	conn, err := pgx.Connect(ctx, coreDSN)
	if err != nil {
		t.Fatal(redactTest(err))
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	return conn.QueryRow(ctx, query, args...)
}

func prepareQueue(t *testing.T, rawURL string) {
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
	if _, err := ch.QueuePurge("q.resolve", false); err != nil {
		t.Fatal(err)
	}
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
	dbName := fmt.Sprintf("daas_resolver_%d", time.Now().UnixNano())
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
