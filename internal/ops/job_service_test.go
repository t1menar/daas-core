package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

func TestRetryFailedAttemptFourBecomesQueuedFive(t *testing.T) {
	store := newMemJobs()
	job := failedJob(kindUpdate, 4)
	job.ErrorCode = strPtr("JOB_STALE")
	job.ErrorMessage = strPtr("временный сбой")
	job.HeadSHA = strPtr(shaA)
	job.BaseSHA = strPtr(shaB)
	job.Commits = []string{shaC, shaD}
	job.ForceFullReanalysis = true
	store.put(job)
	svc := NewJobs(store)

	got, err := svc.Retry(context.Background(), job.ID, "trace-retry")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != statusQueued || got.Attempt != 5 || got.ErrorCode != nil {
		t.Fatalf("job %+v", got)
	}
	if got.ErrorMessage == nil || *got.ErrorMessage != "временный сбой" {
		t.Fatalf("текст ошибки %v", got.ErrorMessage)
	}
	if len(store.commands) != 1 {
		t.Fatalf("команд %d", len(store.commands))
	}
	cmd := store.commands[0]
	if cmd.Exchange != exchangeJobs || cmd.RoutingKey != "job.update" || cmd.JobID != job.ID {
		t.Fatalf("команда %+v", cmd)
	}
	payload := decodePayload(t, cmd.Payload)
	if payload["attempt"] != float64(5) || payload["kind"] != "update" || payload["trace_id"] != "trace-retry" {
		t.Fatalf("payload %s", cmd.Payload)
	}
	if payload["head_sha"] != shaA || payload["base_sha"] != shaB || payload["force_full_reanalysis"] != true {
		t.Fatalf("sha %s", cmd.Payload)
	}
	shas, _ := payload["commit_shas"].([]any)
	if len(shas) != 2 || shas[0] != shaC || shas[1] != shaD {
		t.Fatalf("коммиты %v", payload["commit_shas"])
	}
	if _, ok := payload["expiration_ms"]; ok {
		t.Fatal("у повтора не должно быть паузы")
	}
}

func TestRetryAttemptFiveAndSucceededAreNotRetryable(t *testing.T) {
	store := newMemJobs()
	spent := failedJob(kindInit, 5)
	done := failedJob(kindInit, 1)
	done.Status = statusSucceeded
	running := failedJob(kindInit, 2)
	running.Status = statusRunning
	store.put(spent)
	store.put(done)
	store.put(running)
	svc := NewJobs(store)

	for _, id := range []uuid.UUID{spent.ID, done.ID, running.ID} {
		_, err := svc.Retry(context.Background(), id, "trace")
		if codeOf(err) != "JOB_NOT_RETRYABLE" {
			t.Fatalf("id %s код %s", id, codeOf(err))
		}
	}
	if len(store.commands) != 0 {
		t.Fatal("outbox записан")
	}
	if store.must(spent.ID).Attempt != 5 || store.must(spent.ID).Status != statusFailed {
		t.Fatal("исчерпанная задача изменилась")
	}
	if store.must(done.ID).Status != statusSucceeded {
		t.Fatal("успешная задача изменилась")
	}
}

func TestRetryMissingJob(t *testing.T) {
	_, err := NewJobs(newMemJobs()).Retry(context.Background(), uuid.New(), "trace")
	if codeOf(err) != "JOB_NOT_FOUND" {
		t.Fatalf("код %s", codeOf(err))
	}
}

func TestReanalyzeServiceAndConflict(t *testing.T) {
	store := newMemJobs()
	svc := NewJobs(store)
	serviceID := uuid.New()
	store.addService(serviceID, true)

	first, err := svc.ReanalyzeService(context.Background(), serviceID, "trace-re")
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != statusQueued || first.ServiceID != serviceID || first.JobID == uuid.Nil {
		t.Fatalf("ответ %+v", first)
	}
	created := store.must(first.JobID)
	if created.Kind != kindReanalyze || created.Attempt != 1 || created.Status != statusQueued {
		t.Fatalf("job %+v", created)
	}
	if len(store.commands) != 1 || store.commands[0].RoutingKey != "job.reanalyze" || store.commands[0].Exchange != exchangeJobs {
		t.Fatalf("команда %+v", store.commands)
	}
	payload := decodePayload(t, store.commands[0].Payload)
	if payload["kind"] != "reanalyze" || payload["attempt"] != float64(1) || payload["tenant_id"] == "" {
		t.Fatalf("payload %s", store.commands[0].Payload)
	}

	_, err = svc.ReanalyzeService(context.Background(), serviceID, "trace-re")
	if codeOf(err) != "CONFLICT" {
		t.Fatalf("код %s", codeOf(err))
	}
	if len(store.commands) != 1 {
		t.Fatal("вторая команда при конфликте")
	}

	created.Status = statusFailed
	store.put(created)
	second, err := svc.ReanalyzeService(context.Background(), serviceID, "trace-re-2")
	if err != nil || second.JobID == first.JobID {
		t.Fatalf("повтор после failed %+v %v", second, err)
	}
}

func TestReanalyzeFromJobUsesItsService(t *testing.T) {
	store := newMemJobs()
	serviceID := uuid.New()
	store.addService(serviceID, true)
	source := failedJob(kindUpdate, 1)
	source.ServiceID = serviceID
	source.TenantID = store.services[serviceID].TenantID
	store.put(source)
	active := failedJob(kindReanalyze, 1)
	active.ServiceID = serviceID
	active.Status = statusWaiting
	store.put(active)
	svc := NewJobs(store)

	_, err := svc.ReanalyzeJob(context.Background(), source.ID, "trace")
	if codeOf(err) != "CONFLICT" {
		t.Fatalf("код %s", codeOf(err))
	}
	active.Status = statusCancelled
	store.put(active)
	accepted, err := svc.ReanalyzeJob(context.Background(), source.ID, "trace")
	if err != nil || accepted.ServiceID != serviceID || store.must(accepted.JobID).Kind != kindReanalyze {
		t.Fatalf("ответ %+v %v", accepted, err)
	}
	_, err = svc.ReanalyzeJob(context.Background(), uuid.New(), "trace")
	if codeOf(err) != "JOB_NOT_FOUND" {
		t.Fatalf("нет job: %s", codeOf(err))
	}
	_, err = svc.ReanalyzeService(context.Background(), uuid.New(), "trace")
	if codeOf(err) != "SERVICE_NOT_FOUND" {
		t.Fatalf("нет сервиса: %s", codeOf(err))
	}
	dead := uuid.New()
	store.addService(dead, false)
	_, err = svc.ReanalyzeService(context.Background(), dead, "trace")
	if codeOf(err) != "SERVICE_NOT_FOUND" {
		t.Fatalf("удалённый сервис: %s", codeOf(err))
	}
}

func TestDiagnoseConflictIsPerKind(t *testing.T) {
	store := newMemJobs()
	serviceID := uuid.New()
	store.addService(serviceID, true)
	source := failedJob(kindUpdate, 2)
	source.ServiceID = serviceID
	source.TenantID = store.services[serviceID].TenantID
	store.put(source)
	reanalyze := failedJob(kindReanalyze, 1)
	reanalyze.ServiceID = serviceID
	reanalyze.Status = statusRunning
	store.put(reanalyze)
	svc := NewJobs(store)

	accepted, err := svc.Diagnose(context.Background(), source.ID, "trace-diag")
	if err != nil {
		t.Fatal(err)
	}
	if store.must(accepted.JobID).Kind != kindDiagnose || store.commands[0].RoutingKey != "job.diagnose" {
		t.Fatalf("диагноз %+v %+v", accepted, store.commands)
	}
	_, err = svc.Diagnose(context.Background(), source.ID, "trace-diag")
	if codeOf(err) != "CONFLICT" {
		t.Fatalf("код %s", codeOf(err))
	}
}

func TestCancelDropsCommitsOnlyForBatchingAndQueued(t *testing.T) {
	store := newMemJobs()
	batch := failedJob(kindUpdate, 1)
	batch.Status = statusBatching
	batch.Commits = []string{shaA, shaB}
	queued := failedJob(kindInit, 1)
	queued.Status = statusQueued
	running := failedJob(kindUpdate, 1)
	running.Status = statusRunning
	running.Commits = []string{shaC}
	store.put(batch)
	store.put(queued)
	store.put(running)
	svc := NewJobs(store)

	got, err := svc.Cancel(context.Background(), batch.ID)
	if err != nil || got.Status != statusCancelled || len(store.must(batch.ID).Commits) != 0 {
		t.Fatalf("batch %+v %v commits %v", got, err, store.must(batch.ID).Commits)
	}
	got, err = svc.Cancel(context.Background(), queued.ID)
	if err != nil || got.Status != statusCancelled {
		t.Fatalf("queued %+v %v", got, err)
	}
	_, err = svc.Cancel(context.Background(), running.ID)
	if codeOf(err) != "JOB_NOT_CANCELLABLE" {
		t.Fatalf("код %s", codeOf(err))
	}
	if store.must(running.ID).Status != statusRunning || len(store.must(running.ID).Commits) != 1 {
		t.Fatal("running изменился")
	}
	if len(store.commands) != 0 {
		t.Fatal("отмена пишет брокер")
	}
}

func TestCommandShapes(t *testing.T) {
	job := failedJob(kindInit, 2)
	job.Status = statusQueued
	cmd, err := commandOf(job, "trace-1")
	if err != nil {
		t.Fatal(err)
	}
	assertKeys(t, cmd.Payload, []string{"job_id", "service_id", "tenant_id", "kind", "attempt", "trace_id"}, nil)

	job.Kind = kindResolve
	cmd, err = commandOf(job, "trace-1")
	if err != nil {
		t.Fatal(err)
	}
	if cmd.RoutingKey != "job.resolve" {
		t.Fatal(cmd.RoutingKey)
	}
	assertKeys(t, cmd.Payload, []string{"job_id", "service_id", "kind", "attempt", "trace_id"}, []string{"tenant_id"})

	job.Kind = kindIndex
	job.PriorPayload = []byte(`{"job_id":"` + job.ID.String() + `","service_id":"` + job.ServiceID.String() + `","attempt":1,"embedding_source":"det_v1","full_rebuild":false,"upserts":[{"chunk_id":"00000000-0000-4000-8000-0000000000c1","content_hash":"abc"}],"deletes":[],"trace_id":"old"}`)
	cmd, err = commandOf(job, "trace-new")
	if err != nil {
		t.Fatal(err)
	}
	payload := decodePayload(t, cmd.Payload)
	if payload["attempt"] != float64(2) || payload["embedding_source"] != "det_v1" || payload["trace_id"] != "trace-new" {
		t.Fatalf("index %s", cmd.Payload)
	}
	upserts, _ := payload["upserts"].([]any)
	if len(upserts) != 1 {
		t.Fatalf("upserts %v", payload["upserts"])
	}

	job.PriorPayload = nil
	cmd, err = commandOf(job, "trace-new")
	if err != nil {
		t.Fatal(err)
	}
	payload = decodePayload(t, cmd.Payload)
	if payload["embedding_source"] != "bge_m3" || payload["full_rebuild"] != false {
		t.Fatalf("запасной index %s", cmd.Payload)
	}
	if _, ok := payload["upserts"].([]any); !ok {
		t.Fatal("upserts не массив")
	}
}

func TestListFiltersAndOrders(t *testing.T) {
	store := newMemJobs()
	serviceID := uuid.New()
	older := failedJob(kindInit, 1)
	older.ServiceID = serviceID
	older.Status = statusQueued
	older.CreatedAt = time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	newer := failedJob(kindUpdate, 1)
	newer.ServiceID = serviceID
	newer.Status = statusFailed
	newer.CreatedAt = older.CreatedAt.Add(time.Minute)
	other := failedJob(kindInit, 1)
	other.Status = statusFailed
	other.CreatedAt = newer.CreatedAt
	store.put(older)
	store.put(newer)
	store.put(other)
	svc := NewJobs(store)

	page, err := svc.List(context.Background(), Filter{ServiceID: &serviceID, Status: statusFailed})
	if err != nil || len(page) != 1 || page[0].ID != newer.ID {
		t.Fatalf("фильтр %+v %v", page, err)
	}
	all, err := svc.List(context.Background(), Filter{})
	if err != nil || len(all) != 3 || !all[0].CreatedAt.After(all[2].CreatedAt) {
		t.Fatalf("порядок %+v %v", all, err)
	}
}

func TestHTTPRejectsUnknownJobStatus(t *testing.T) {
	rec := requestOps(mountJobs(newMemJobs()), http.MethodGet, "/api/v1/ops/jobs?status=nope", "")
	assertHTTPCode(t, rec, http.StatusBadRequest, "VALIDATION_ERROR")
}

func TestHTTPListEmptyObject(t *testing.T) {
	rec := requestOps(mountJobs(newMemJobs()), http.MethodGet, "/api/v1/ops/jobs", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d %s", rec.Code, rec.Body.Bytes())
	}
	page := decodePayload(t, rec.Body.Bytes())
	assertOnlyKeys(t, page, []string{"items"})
	items, ok := page["items"].([]any)
	if !ok || len(items) != 0 {
		t.Fatalf("items %s", rec.Body.Bytes())
	}
}

func TestHTTPJobAdminMatchesContract(t *testing.T) {
	store := newMemJobs()
	serviceID := uuid.New()
	store.addService(serviceID, true)
	job := failedJob(kindUpdate, 4)
	job.ServiceID = serviceID
	job.TenantID = store.services[serviceID].TenantID
	job.ErrorCode = strPtr("JOB_STALE")
	job.Steps = []Step{{Code: "chunks", Status: "failed", ErrorCode: strPtr("JOB_STALE")}, {Code: "api", Status: "succeeded"}}
	job.DiagnoseReport = []byte(`["не объект"]`)
	svcRow := store.services[serviceID]
	svcRow.TargetBranch = "main"
	svcRow.TargetBranchSource = "explicit"
	store.services[serviceID] = svcRow
	store.put(job)
	handler := mountJobs(store)

	retry := requestOps(handler, http.MethodPost, "/api/v1/ops/jobs/"+job.ID.String()+"/retry", "")
	if retry.Code != http.StatusAccepted {
		t.Fatalf("retry %d %s", retry.Code, retry.Body.Bytes())
	}
	body := decodePayload(t, retry.Body.Bytes())
	if body["status"] != statusQueued || body["attempt"] != float64(5) || body["error_code"] != nil {
		t.Fatalf("тело %s", retry.Body.Bytes())
	}
	if body["diagnose_report"] != nil {
		t.Fatalf("отчёт %v", body["diagnose_report"])
	}
	steps, _ := body["steps"].([]any)
	if len(steps) != 2 {
		t.Fatalf("шаги %v", body["steps"])
	}
	first, _ := steps[0].(map[string]any)
	if first["step_code"] != "api" {
		t.Fatalf("порядок шагов %v", body["steps"])
	}
	assertOnlyKeys(t, body, jobKeys)

	spent := requestOps(handler, http.MethodPost, "/api/v1/ops/jobs/"+job.ID.String()+"/retry", "")
	assertHTTPCode(t, spent, http.StatusConflict, "JOB_NOT_RETRYABLE")

	reanalyze := requestOps(handler, http.MethodPost, "/api/v1/ops/services/"+serviceID.String()+"/reanalyze", "")
	if reanalyze.Code != http.StatusAccepted {
		t.Fatalf("reanalyze %d %s", reanalyze.Code, reanalyze.Body.Bytes())
	}
	accepted := decodePayload(t, reanalyze.Body.Bytes())
	if accepted["service_id"] != serviceID.String() || accepted["status"] != statusQueued || accepted["target_branch"] != "main" || accepted["target_branch_source"] != "explicit" {
		t.Fatalf("accepted %s", reanalyze.Body.Bytes())
	}
	again := requestOps(handler, http.MethodPost, "/api/v1/ops/jobs/"+job.ID.String()+"/reanalyze", "")
	assertHTTPCode(t, again, http.StatusConflict, "CONFLICT")

	diagnose := requestOps(handler, http.MethodPost, "/api/v1/ops/jobs/"+job.ID.String()+"/diagnose", "")
	if diagnose.Code != http.StatusAccepted {
		t.Fatalf("diagnose %d %s", diagnose.Code, diagnose.Body.Bytes())
	}
	dup := requestOps(handler, http.MethodPost, "/api/v1/ops/jobs/"+job.ID.String()+"/diagnose", "")
	assertHTTPCode(t, dup, http.StatusConflict, "CONFLICT")

	batch := failedJob(kindUpdate, 1)
	batch.Status = statusBatching
	batch.ServiceID = serviceID
	batch.Commits = []string{shaA}
	store.put(batch)
	cancel := requestOps(handler, http.MethodPost, "/api/v1/ops/jobs/"+batch.ID.String()+"/cancel", "")
	if cancel.Code != http.StatusOK {
		t.Fatalf("cancel %d %s", cancel.Code, cancel.Body.Bytes())
	}
	if decodePayload(t, cancel.Body.Bytes())["status"] != statusCancelled || len(store.must(batch.ID).Commits) != 0 {
		t.Fatalf("cancel body %s", cancel.Body.Bytes())
	}
	running := failedJob(kindInit, 1)
	running.Status = statusRunning
	running.ServiceID = serviceID
	store.put(running)
	denied := requestOps(handler, http.MethodPost, "/api/v1/ops/jobs/"+running.ID.String()+"/cancel", "")
	assertHTTPCode(t, denied, http.StatusConflict, "JOB_NOT_CANCELLABLE")

	missing := requestOps(handler, http.MethodGet, "/api/v1/ops/jobs/"+uuid.NewString(), "")
	assertHTTPCode(t, missing, http.StatusNotFound, "JOB_NOT_FOUND")

	list := requestOps(handler, http.MethodGet, "/api/v1/ops/jobs?service_id="+serviceID.String()+"&status=cancelled", "")
	if list.Code != http.StatusOK {
		t.Fatalf("list %d %s", list.Code, list.Body.Bytes())
	}
	page := decodePayload(t, list.Body.Bytes())
	assertOnlyKeys(t, page, []string{"items"})
	items, _ := page["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items %s", list.Body.Bytes())
	}
}

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	shaC = "cccccccccccccccccccccccccccccccccccccccc"
	shaD = "dddddddddddddddddddddddddddddddddddddddd"
)

var jobKeys = []string{
	"id", "service_id", "kind", "status", "base_sha", "head_sha", "attempt",
	"force_full_reanalysis", "error_code", "error_message", "token_usage",
	"diagnose_report", "steps",
}

func failedJob(kind string, attempt int) Job {
	return Job{
		ID:        uuid.New(),
		ServiceID: uuid.New(),
		TenantID:  uuid.New(),
		Kind:      kind,
		Status:    statusFailed,
		Attempt:   attempt,
		Steps:     []Step{},
	}
}

func strPtr(value string) *string { return &value }

func codeOf(err error) string {
	var domain *httpx.Error
	if errorsAs(err, &domain) {
		return domain.Code
	}
	return ""
}

func errorsAs(err error, target **httpx.Error) bool {
	if err == nil {
		return false
	}
	domain, ok := err.(*httpx.Error)
	if ok {
		*target = domain
		return true
	}
	return false
}

func decodePayload(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatal(err)
	}
	obj, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("не объект %s", raw)
	}
	out := map[string]any{}
	for key, item := range obj {
		out[key] = numberOr(item)
	}
	return out
}

func numberOr(value any) any {
	number, ok := value.(json.Number)
	if !ok {
		switch typed := value.(type) {
		case map[string]any:
			out := map[string]any{}
			for key, item := range typed {
				out[key] = numberOr(item)
			}
			return out
		case []any:
			out := make([]any, len(typed))
			for i, item := range typed {
				out[i] = numberOr(item)
			}
			return out
		default:
			return value
		}
	}
	if i, err := number.Int64(); err == nil {
		return float64(i)
	}
	f, err := number.Float64()
	if err != nil {
		return number.String()
	}
	return f
}

func assertKeys(t *testing.T, raw []byte, want, absent []string) {
	t.Helper()
	payload := decodePayload(t, raw)
	for _, key := range want {
		if _, ok := payload[key]; !ok {
			t.Fatalf("нет %s в %s", key, raw)
		}
	}
	for _, key := range absent {
		if _, ok := payload[key]; ok {
			t.Fatalf("лишнее %s в %s", key, raw)
		}
	}
}

func assertOnlyKeys(t *testing.T, obj map[string]any, keys []string) {
	t.Helper()
	allowed := map[string]struct{}{}
	for _, key := range keys {
		allowed[key] = struct{}{}
		if _, ok := obj[key]; !ok {
			t.Fatalf("нет %s", key)
		}
	}
	for key := range obj {
		if _, ok := allowed[key]; !ok {
			t.Fatalf("лишнее поле %s", key)
		}
	}
}

func assertHTTPCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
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

func mountJobs(store JobStore) http.Handler {
	return httpx.New(httpx.Deps{Mount: func(mux *http.ServeMux) {
		Mount(mux, NewJobs(store))
	}})
}

func requestOps(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

type memService struct {
	ServiceRef
	Live bool
}

type memStore struct {
	jobs     map[uuid.UUID]Job
	services map[uuid.UUID]memService
	commands []Command
}

func newMemJobs() *memStore {
	return &memStore{jobs: map[uuid.UUID]Job{}, services: map[uuid.UUID]memService{}}
}

func (m *memStore) put(job Job) {
	m.jobs[job.ID] = cloneJob(job)
}

func (m *memStore) must(id uuid.UUID) Job {
	job, ok := m.jobs[id]
	if !ok {
		return Job{}
	}
	return cloneJob(job)
}

func (m *memStore) addService(id uuid.UUID, live bool) {
	m.services[id] = memService{
		ServiceRef: ServiceRef{
			ID:                 id,
			TenantID:           uuid.New(),
			TargetBranch:       "",
			TargetBranchSource: "default",
		},
		Live: live,
	}
}

func (m *memStore) List(context.Context, Filter) ([]Job, error) {
	out := make([]Job, 0, len(m.jobs))
	for _, job := range m.jobs {
		out = append(out, cloneJob(job))
	}
	return out, nil
}

func (m *memStore) Get(_ context.Context, id uuid.UUID) (Job, error) {
	job, ok := m.jobs[id]
	if !ok {
		return Job{}, errJobNotFound
	}
	return cloneJob(job), nil
}

func (m *memStore) Retry(_ context.Context, id uuid.UUID, _ string, decide func(Job) (Decision, error)) (Job, error) {
	job, ok := m.jobs[id]
	if !ok {
		return Job{}, errJobNotFound
	}
	decision, err := decide(cloneJob(job))
	if err != nil {
		return Job{}, err
	}
	m.jobs[decision.Job.ID] = cloneJob(decision.Job)
	if decision.Command != nil {
		m.commands = append(m.commands, *decision.Command)
	}
	return cloneJob(decision.Job), nil
}

func (m *memStore) Spawn(_ context.Context, req SpawnRequest, decide func(SpawnView) (Decision, error)) (Accepted, error) {
	view := SpawnView{FromJob: req.JobID != nil}
	var serviceID uuid.UUID
	if req.JobID != nil {
		job, ok := m.jobs[*req.JobID]
		if ok {
			view.FoundJob = true
			serviceID = job.ServiceID
		}
	} else if req.ServiceID != nil {
		serviceID = *req.ServiceID
	}
	if svc, ok := m.services[serviceID]; ok {
		view.FoundService = true
		view.Live = svc.Live
		view.Service = svc.ServiceRef
		view.Active = m.active(serviceID, req.Kind)
	}
	decision, err := decide(view)
	if err != nil {
		return Accepted{}, err
	}
	m.jobs[decision.Job.ID] = cloneJob(decision.Job)
	if decision.Command != nil {
		m.commands = append(m.commands, *decision.Command)
	}
	return Accepted{
		ServiceID:          decision.Job.ServiceID,
		JobID:              decision.Job.ID,
		TargetBranch:       view.Service.TargetBranch,
		TargetBranchSource: view.Service.TargetBranchSource,
		Status:             decision.Job.Status,
	}, nil
}

func (m *memStore) Cancel(_ context.Context, id uuid.UUID, decide func(Job) (Decision, error)) (Job, error) {
	job, ok := m.jobs[id]
	if !ok {
		return Job{}, errJobNotFound
	}
	decision, err := decide(cloneJob(job))
	if err != nil {
		return Job{}, err
	}
	if decision.DropCommits {
		decision.Job.Commits = nil
	}
	m.jobs[decision.Job.ID] = cloneJob(decision.Job)
	return cloneJob(decision.Job), nil
}

func (m *memStore) active(serviceID uuid.UUID, kind string) bool {
	for _, job := range m.jobs {
		if job.ServiceID == serviceID && job.Kind == kind && isActive(job.Status) {
			return true
		}
	}
	return false
}

func cloneJob(job Job) Job {
	if job.Steps != nil {
		job.Steps = append([]Step(nil), job.Steps...)
	}
	if job.Commits != nil {
		job.Commits = append([]string(nil), job.Commits...)
	}
	if job.PriorPayload != nil {
		job.PriorPayload = append([]byte(nil), job.PriorPayload...)
	}
	return job
}
