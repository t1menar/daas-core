package ops_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/ops"
	"github.com/t1menar/daas-core/internal/platform/httpx"
)

const (
	dbSHA1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	dbSHA2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	dbSHA3 = "cccccccccccccccccccccccccccccccccccccccc"
	dbSHA4 = "dddddddddddddddddddddddddddddddddddddddd"
)

func TestDBACCore019Retry(t *testing.T) {
	requireDB(t)
	resetDLQ(t)
	serviceID := insertOpsService(t)
	jobID := insertOpsJob(t, serviceID, "update", "failed", 4, true)
	execSQL(t, `UPDATE job SET error_code = 'JOB_STALE', error_message = 'временный сбой', base_sha = $2, head_sha = $3, force_full_reanalysis = true WHERE id = $1::uuid`, jobID.String(), dbSHA1, dbSHA2)
	execSQL(t, `INSERT INTO job_commit (service_id, sha, job_id, position) VALUES ($1::uuid, $2, $3::uuid, 1), ($1::uuid, $4, $3::uuid, 2)`, serviceID.String(), dbSHA3, jobID.String(), dbSHA4)

	rec := opsRequest(opsHandler(), http.MethodPost, "/api/v1/ops/jobs/"+jobID.String()+"/retry", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry %d %s", rec.Code, rec.Body.Bytes())
	}
	body := decodeOps(t, rec.Body.Bytes())
	if body["status"] != "queued" || body["attempt"] != float64(5) || body["error_code"] != nil {
		t.Fatalf("тело %s", rec.Body.Bytes())
	}
	if textQuery(t, `SELECT status FROM job WHERE id = $1::uuid`, jobID.String()) != "queued" {
		t.Fatal("статус в базе не queued")
	}
	if countQuery(t, `SELECT attempt FROM job WHERE id = $1::uuid`, jobID.String()) != 5 {
		t.Fatal("attempt не 5")
	}
	if countQuery(t, `SELECT count(*) FROM job WHERE id = $1::uuid AND error_code IS NULL`, jobID.String()) != 1 {
		t.Fatal("error_code не очищен")
	}
	if textQuery(t, `SELECT error_message FROM job WHERE id = $1::uuid`, jobID.String()) != "временный сбой" {
		t.Fatal("error_message стёрт")
	}
	if countQuery(t, `SELECT count(*) FROM outbox WHERE aggregate_id = $1::uuid AND exchange = 'daas.jobs' AND routing_key = 'job.update' AND state = 'pending' AND expiration_ms IS NULL`, jobID.String()) != 1 {
		t.Fatal("нет outbox job.update")
	}
	if countQuery(t, `SELECT count(*) FROM outbox WHERE exchange = 'daas.retry'`) != 0 {
		t.Fatal("повтор записал daas.retry")
	}
	payload := decodeOps(t, []byte(textQuery(t, `SELECT payload::text FROM outbox WHERE aggregate_id = $1::uuid AND routing_key = 'job.update'`, jobID.String())))
	trace := rec.Header().Get("X-Trace-Id")
	if payload["attempt"] != float64(5) || payload["kind"] != "update" || payload["trace_id"] != trace || payload["head_sha"] != dbSHA2 || payload["base_sha"] != dbSHA1 || payload["force_full_reanalysis"] != true {
		t.Fatalf("payload %v", payload)
	}
	shas, _ := payload["commit_shas"].([]any)
	if len(shas) != 2 || shas[0] != dbSHA3 || shas[1] != dbSHA4 || payload["tenant_id"] == "" || payload["service_id"] != serviceID.String() {
		t.Fatalf("коммиты %v", payload)
	}

	spent := insertOpsJob(t, serviceID, "init", "failed", 5, false)
	denied := opsRequest(opsHandler(), http.MethodPost, "/api/v1/ops/jobs/"+spent.String()+"/retry", "")
	assertOpsCode(t, denied, http.StatusConflict, "JOB_NOT_RETRYABLE")
	if textQuery(t, `SELECT status FROM job WHERE id = $1::uuid`, spent.String()) != "failed" || countQuery(t, `SELECT attempt FROM job WHERE id = $1::uuid`, spent.String()) != 5 {
		t.Fatal("исчерпанная задача изменилась")
	}
	if countQuery(t, `SELECT count(*) FROM outbox WHERE aggregate_id = $1::uuid`, spent.String()) != 0 {
		t.Fatal("outbox у исчерпанной задачи")
	}

	done := insertOpsJob(t, serviceID, "init", "succeeded", 1, false)
	succeeded := opsRequest(opsHandler(), http.MethodPost, "/api/v1/ops/jobs/"+done.String()+"/retry", "")
	assertOpsCode(t, succeeded, http.StatusConflict, "JOB_NOT_RETRYABLE")
	if textQuery(t, `SELECT status FROM job WHERE id = $1::uuid`, done.String()) != "succeeded" {
		t.Fatal("успешная задача изменилась")
	}
}

func TestDBACCore020Reanalyze(t *testing.T) {
	requireDB(t)
	resetDLQ(t)
	serviceID := insertOpsService(t)
	handler := opsHandler()
	first := opsRequest(handler, http.MethodPost, "/api/v1/ops/services/"+serviceID.String()+"/reanalyze", "")
	if first.Code != http.StatusAccepted {
		t.Fatalf("reanalyze %d %s", first.Code, first.Body.Bytes())
	}
	accepted := decodeOps(t, first.Body.Bytes())
	jobID, _ := accepted["job_id"].(string)
	if accepted["service_id"] != serviceID.String() || accepted["status"] != "queued" || accepted["target_branch"] != "" || accepted["target_branch_source"] != "default" || jobID == "" {
		t.Fatalf("ответ %s", first.Body.Bytes())
	}
	if textQuery(t, `SELECT kind FROM job WHERE id = $1::uuid`, jobID) != "reanalyze" || textQuery(t, `SELECT status FROM job WHERE id = $1::uuid`, jobID) != "queued" {
		t.Fatal("в базе не reanalyze queued")
	}
	if countQuery(t, `SELECT attempt FROM job WHERE id = $1::uuid`, jobID) != 1 {
		t.Fatal("attempt не 1")
	}
	if countQuery(t, `SELECT count(*) FROM outbox WHERE aggregate_id = $1::uuid AND exchange = 'daas.jobs' AND routing_key = 'job.reanalyze' AND state = 'pending'`, jobID) != 1 {
		t.Fatal("нет outbox job.reanalyze")
	}
	payload := decodeOps(t, []byte(textQuery(t, `SELECT payload::text FROM outbox WHERE aggregate_id = $1::uuid`, jobID)))
	if payload["kind"] != "reanalyze" || payload["attempt"] != float64(1) || payload["trace_id"] != first.Header().Get("X-Trace-Id") || payload["service_id"] != serviceID.String() {
		t.Fatalf("payload %v", payload)
	}

	again := opsRequest(handler, http.MethodPost, "/api/v1/ops/services/"+serviceID.String()+"/reanalyze", "")
	assertOpsCode(t, again, http.StatusConflict, "CONFLICT")
	if countQuery(t, `SELECT count(*) FROM job WHERE service_id = $1::uuid AND kind = 'reanalyze'`, serviceID.String()) != 1 {
		t.Fatal("конфликт создал вторую задачу")
	}

	execSQL(t, `UPDATE job SET status = 'failed' WHERE id = $1::uuid`, jobID)
	second := opsRequest(handler, http.MethodPost, "/api/v1/ops/jobs/"+jobID+"/reanalyze", "")
	if second.Code != http.StatusAccepted {
		t.Fatalf("повтор %d %s", second.Code, second.Body.Bytes())
	}
	secondID, _ := decodeOps(t, second.Body.Bytes())["job_id"].(string)
	if secondID == "" || secondID == jobID {
		t.Fatalf("новый id %s", second.Body.Bytes())
	}
	execSQL(t, `UPDATE job SET status = 'running' WHERE id = $1::uuid`, secondID)
	blocked := opsRequest(handler, http.MethodPost, "/api/v1/ops/services/"+serviceID.String()+"/reanalyze", "")
	assertOpsCode(t, blocked, http.StatusConflict, "CONFLICT")

	missing := opsRequest(handler, http.MethodPost, "/api/v1/ops/services/"+uuid.NewString()+"/reanalyze", "")
	assertOpsCode(t, missing, http.StatusNotFound, "SERVICE_NOT_FOUND")
	execSQL(t, `UPDATE service SET deleted_at = now() WHERE id = $1::uuid`, serviceID.String())
	gone := opsRequest(handler, http.MethodPost, "/api/v1/ops/services/"+serviceID.String()+"/reanalyze", "")
	assertOpsCode(t, gone, http.StatusNotFound, "SERVICE_NOT_FOUND")
}

func TestDBACCore021Diagnose(t *testing.T) {
	requireDB(t)
	resetDLQ(t)
	serviceID := insertOpsService(t)
	source := insertOpsJob(t, serviceID, "update", "succeeded", 1, false)
	handler := opsHandler()
	first := opsRequest(handler, http.MethodPost, "/api/v1/ops/jobs/"+source.String()+"/diagnose", "")
	if first.Code != http.StatusAccepted {
		t.Fatalf("diagnose %d %s", first.Code, first.Body.Bytes())
	}
	accepted := decodeOps(t, first.Body.Bytes())
	jobID, _ := accepted["job_id"].(string)
	if accepted["status"] != "queued" || accepted["service_id"] != serviceID.String() || jobID == source.String() {
		t.Fatalf("ответ %s", first.Body.Bytes())
	}
	if textQuery(t, `SELECT kind FROM job WHERE id = $1::uuid`, jobID) != "diagnose" {
		t.Fatal("kind не diagnose")
	}
	if countQuery(t, `SELECT count(*) FROM outbox WHERE aggregate_id = $1::uuid AND exchange = 'daas.jobs' AND routing_key = 'job.diagnose' AND state = 'pending'`, jobID) != 1 {
		t.Fatal("нет outbox job.diagnose")
	}
	payload := decodeOps(t, []byte(textQuery(t, `SELECT payload::text FROM outbox WHERE aggregate_id = $1::uuid`, jobID)))
	if payload["kind"] != "diagnose" || payload["attempt"] != float64(1) || payload["service_id"] != serviceID.String() {
		t.Fatalf("payload %v", payload)
	}
	if _, ok := payload["tenant_id"].(string); !ok || payload["tenant_id"] == "" {
		t.Fatal("нет tenant_id")
	}

	again := opsRequest(handler, http.MethodPost, "/api/v1/ops/jobs/"+source.String()+"/diagnose", "")
	assertOpsCode(t, again, http.StatusConflict, "CONFLICT")
	if countQuery(t, `SELECT count(*) FROM job WHERE service_id = $1::uuid AND kind = 'diagnose'`, serviceID.String()) != 1 {
		t.Fatal("конфликт создал второй диагноз")
	}

	execSQL(t, `UPDATE job SET status = 'waiting_llm' WHERE id = $1::uuid`, jobID)
	waiting := opsRequest(handler, http.MethodPost, "/api/v1/ops/jobs/"+source.String()+"/diagnose", "")
	assertOpsCode(t, waiting, http.StatusConflict, "CONFLICT")

	unknown := opsRequest(handler, http.MethodPost, "/api/v1/ops/jobs/"+uuid.NewString()+"/diagnose", "")
	assertOpsCode(t, unknown, http.StatusNotFound, "JOB_NOT_FOUND")
}

func TestDBACCore032Cancel(t *testing.T) {
	requireDB(t)
	resetDLQ(t)
	serviceID := insertOpsService(t)
	jobID := insertOpsJob(t, serviceID, "update", "batching", 1, false)
	other := insertOpsJob(t, serviceID, "init", "queued", 1, false)
	execSQL(t, `
		INSERT INTO job_commit (service_id, sha, job_id, position) VALUES
		($1::uuid, $2, $3::uuid, 1),
		($1::uuid, $4, $3::uuid, 2),
		($1::uuid, $5, $6::uuid, 1)
	`, serviceID.String(), dbSHA1, jobID.String(), dbSHA2, dbSHA3, other.String())
	execSQL(t, `INSERT INTO job_file (job_id, path, status) VALUES ($1::uuid, 'README.md', 'modified')`, jobID.String())

	rec := opsRequest(opsHandler(), http.MethodPost, "/api/v1/ops/jobs/"+jobID.String()+"/cancel", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel %d %s", rec.Code, rec.Body.Bytes())
	}
	if decodeOps(t, rec.Body.Bytes())["status"] != "cancelled" {
		t.Fatalf("тело %s", rec.Body.Bytes())
	}
	if textQuery(t, `SELECT status FROM job WHERE id = $1::uuid`, jobID.String()) != "cancelled" {
		t.Fatal("статус не cancelled")
	}
	if countQuery(t, `SELECT count(*) FROM job_commit WHERE job_id = $1::uuid`, jobID.String()) != 0 {
		t.Fatal("job_commit остались")
	}
	if countQuery(t, `SELECT count(*) FROM job_commit WHERE job_id = $1::uuid`, other.String()) != 1 {
		t.Fatal("сняты коммиты другого job")
	}
	if countQuery(t, `SELECT count(*) FROM job_file WHERE job_id = $1::uuid`, jobID.String()) != 1 {
		t.Fatal("job_file удалён вместе с отменой")
	}
	execSQL(t, `INSERT INTO job_commit (service_id, sha, job_id, position) VALUES ($1::uuid, $2, $3::uuid, 1)`, serviceID.String(), dbSHA1, other.String())
	if countQuery(t, `SELECT count(*) FROM job_commit WHERE service_id = $1::uuid AND sha = $2`, serviceID.String(), dbSHA1) != 1 {
		t.Fatal("sha нельзя прислать снова")
	}

	running := insertOpsJob(t, serviceID, "update", "running", 2, false)
	execSQL(t, `INSERT INTO job_commit (service_id, sha, job_id, position) VALUES ($1::uuid, $2, $3::uuid, 1)`, serviceID.String(), dbSHA4, running.String())
	denied := opsRequest(opsHandler(), http.MethodPost, "/api/v1/ops/jobs/"+running.String()+"/cancel", "")
	assertOpsCode(t, denied, http.StatusConflict, "JOB_NOT_CANCELLABLE")
	if textQuery(t, `SELECT status FROM job WHERE id = $1::uuid`, running.String()) != "running" {
		t.Fatal("running сменил статус")
	}
	if countQuery(t, `SELECT count(*) FROM job_commit WHERE job_id = $1::uuid`, running.String()) != 1 {
		t.Fatal("коммиты running удалены")
	}
}

func TestDBGetJobAndList(t *testing.T) {
	requireDB(t)
	resetDLQ(t)
	serviceID := insertOpsService(t)
	other := insertOpsService(t)
	older := insertOpsJob(t, serviceID, "init", "failed", 1, false)
	newer := insertOpsJob(t, serviceID, "diagnose", "succeeded", 1, false)
	foreign := insertOpsJob(t, other, "init", "failed", 1, false)
	execSQL(t, `UPDATE job SET created_at = $2::timestamptz, diagnose_report = '{"summary":"сбой"}'::jsonb, token_usage = 3 WHERE id = $1::uuid`, newer.String(), time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC).Format(time.RFC3339))
	execSQL(t, `UPDATE job SET created_at = $2::timestamptz WHERE id = $1::uuid`, older.String(), time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC).Format(time.RFC3339))
	execSQL(t, `INSERT INTO job_step (job_id, service_id, step_code, status, error_code) VALUES ($1::uuid, $2::uuid, 'chunks', 'failed', 'JOB_STALE'), ($1::uuid, $2::uuid, 'api', 'succeeded', NULL)`, newer.String(), serviceID.String())

	handler := opsHandler()
	got := opsRequest(handler, http.MethodGet, "/api/v1/ops/jobs/"+newer.String(), "")
	if got.Code != http.StatusOK {
		t.Fatalf("get %d %s", got.Code, got.Body.Bytes())
	}
	body := decodeOps(t, got.Body.Bytes())
	if body["kind"] != "diagnose" || body["token_usage"] != float64(3) {
		t.Fatalf("карточка %s", got.Body.Bytes())
	}
	report, _ := body["diagnose_report"].(map[string]any)
	if report["summary"] != "сбой" {
		t.Fatalf("отчёт %v", body["diagnose_report"])
	}
	steps, _ := body["steps"].([]any)
	if len(steps) != 2 {
		t.Fatalf("шаги %v", body["steps"])
	}
	first, _ := steps[0].(map[string]any)
	second, _ := steps[1].(map[string]any)
	if first["step_code"] != "api" || second["step_code"] != "chunks" || second["error_code"] != "JOB_STALE" {
		t.Fatalf("порядок %v", body["steps"])
	}

	execSQL(t, `UPDATE job SET diagnose_report = '["не объект"]'::jsonb WHERE id = $1::uuid`, older.String())
	raw := opsRequest(handler, http.MethodGet, "/api/v1/ops/jobs/"+older.String(), "")
	if decodeOps(t, raw.Body.Bytes())["diagnose_report"] != nil {
		t.Fatalf("не объект %s", raw.Body.Bytes())
	}

	list := opsRequest(handler, http.MethodGet, "/api/v1/ops/jobs?service_id="+serviceID.String()+"&status=failed", "")
	if list.Code != http.StatusOK {
		t.Fatalf("list %d %s", list.Code, list.Body.Bytes())
	}
	page := decodeOps(t, list.Body.Bytes())
	if _, ok := page["next_cursor"]; ok {
		t.Fatal("у списка нет пагинации в OpenAPI")
	}
	items, _ := page["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("фильтр %s", list.Body.Bytes())
	}
	item, _ := items[0].(map[string]any)
	if item["id"] != older.String() {
		t.Fatalf("фильтр вернул %v", item["id"])
	}

	all := opsRequest(handler, http.MethodGet, "/api/v1/ops/jobs?service_id="+serviceID.String(), "")
	allItems, _ := decodeOps(t, all.Body.Bytes())["items"].([]any)
	if len(allItems) != 2 {
		t.Fatalf("страница %s", all.Body.Bytes())
	}
	firstItem, _ := allItems[0].(map[string]any)
	if firstItem["id"] != newer.String() {
		t.Fatalf("порядок %v", firstItem["id"])
	}
	foreignList := opsRequest(handler, http.MethodGet, "/api/v1/ops/jobs?service_id="+other.String(), "")
	foreignItems, _ := decodeOps(t, foreignList.Body.Bytes())["items"].([]any)
	if len(foreignItems) != 1 {
		t.Fatalf("чужой сервис %s", foreignList.Body.Bytes())
	}
	foreignItem, _ := foreignItems[0].(map[string]any)
	if foreignItem["id"] != foreign.String() {
		t.Fatalf("чужая задача %v", foreignItem["id"])
	}

	missing := opsRequest(handler, http.MethodGet, "/api/v1/ops/jobs/"+uuid.NewString(), "")
	assertOpsCode(t, missing, http.StatusNotFound, "JOB_NOT_FOUND")
}

func TestDBIndexRetryKeepsPriorChunks(t *testing.T) {
	requireDB(t)
	resetDLQ(t)
	serviceID := insertOpsService(t)
	jobID := insertOpsJob(t, serviceID, "index", "failed", 2, false)
	tenantID := textQuery(t, `SELECT tenant_id::text FROM service WHERE id = $1::uuid`, serviceID.String())
	prior := `{"job_id":"` + jobID.String() + `","service_id":"` + serviceID.String() + `","attempt":1,"embedding_source":"det_v1","full_rebuild":false,"upserts":[{"chunk_id":"00000000-0000-4000-8000-0000000000c1","content_hash":"abc"}],"deletes":[],"trace_id":"old"}`
	execSQL(t, `
		INSERT INTO outbox (exchange, routing_key, aggregate_type, aggregate_id, payload, tenant_id, service_id)
		VALUES ('daas.jobs', 'job.index', 'job', $1::uuid, $2::jsonb, $3::uuid, $4::uuid)
	`, jobID.String(), prior, tenantID, serviceID.String())

	rec := opsRequest(opsHandler(), http.MethodPost, "/api/v1/ops/jobs/"+jobID.String()+"/retry", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry %d %s", rec.Code, rec.Body.Bytes())
	}
	payload := decodeOps(t, []byte(textQuery(t, `
		SELECT payload::text FROM outbox
		WHERE aggregate_id = $1::uuid AND routing_key = 'job.index'
		ORDER BY id DESC LIMIT 1
	`, jobID.String())))
	if payload["attempt"] != float64(3) || payload["embedding_source"] != "det_v1" || payload["trace_id"] != rec.Header().Get("X-Trace-Id") {
		t.Fatalf("payload %v", payload)
	}
	upserts, _ := payload["upserts"].([]any)
	if len(upserts) != 1 {
		t.Fatalf("чанки %v", payload["upserts"])
	}
}

func opsHandler() http.Handler {
	return httpx.New(httpx.Deps{Mount: func(mux *http.ServeMux) {
		ops.Mount(mux, ops.NewJobs(ops.NewRepo(coreDSN)))
	}})
}

func opsRequest(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func insertOpsService(t *testing.T) uuid.UUID {
	t.Helper()
	tenantID := uuid.New()
	serviceID := uuid.New()
	name := "svc" + strings.ReplaceAll(serviceID.String(), "-", "")[:12]
	execSQL(t, `
		INSERT INTO tenant (id, org_id, name)
		VALUES ($1::uuid, '00000000-0000-4000-8000-000000000001', $2)
	`, tenantID.String(), "t-"+name)
	execSQL(t, `
		INSERT INTO service (id, tenant_id, name, repo_url)
		VALUES ($1::uuid, $2::uuid, $3, 'https://github.com/example/checkout')
	`, serviceID.String(), tenantID.String(), name)
	return serviceID
}

func insertOpsJob(t *testing.T, serviceID uuid.UUID, kind, status string, attempt int, withReport bool) uuid.UUID {
	t.Helper()
	jobID := uuid.New()
	execSQL(t, `
		INSERT INTO job (id, service_id, kind, status, attempt)
		VALUES ($1::uuid, $2::uuid, $3::job_kind, $4::job_status, $5)
	`, jobID.String(), serviceID.String(), kind, status, attempt)
	if withReport {
		execSQL(t, `UPDATE job SET diagnose_report = '{"kept":true}'::jsonb WHERE id = $1::uuid`, jobID.String())
	}
	return jobID
}

func textQuery(t *testing.T, query string, args ...any) string {
	t.Helper()
	var value string
	if err := queryRow(t, query, args...).Scan(&value); err != nil {
		t.Fatal(redactTest(err))
	}
	return value
}

func decodeOps(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("json %v %s", err, raw)
	}
	obj, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("не объект %s", raw)
	}
	return normalizeOps(obj)
}

func normalizeOps(obj map[string]any) map[string]any {
	out := map[string]any{}
	for key, item := range obj {
		out[key] = normalizeOpsValue(item)
	}
	return out
}

func normalizeOpsValue(value any) any {
	switch typed := value.(type) {
	case json.Number:
		if i, err := typed.Int64(); err == nil {
			return float64(i)
		}
		f, err := typed.Float64()
		if err != nil {
			return typed.String()
		}
		return f
	case map[string]any:
		return normalizeOps(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = normalizeOpsValue(item)
		}
		return out
	default:
		return value
	}
}

func assertOpsCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("код %d тело %s", rec.Code, rec.Body.Bytes())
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
		t.Fatalf("код ошибки %s тело %s", body.Error.Code, rec.Body.Bytes())
	}
}
