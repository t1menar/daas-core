package ops

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

var (
	errJobNotFound     = errors.New("задача не найдена")
	errServiceNotFound = errors.New("сервис не найден")
	errNotRetryable    = errors.New("задача не повторяется")
	errAttemptsSpent   = errors.New("попытки исчерпаны")
	errNotCancellable  = errors.New("задачу нельзя отменить")
	errConflict        = errors.New("активная задача уже есть")
	errUnknownKind     = errors.New("неизвестный вид задачи")
	errJobStore        = errors.New("не удалось записать задачу")
)

// Jobs выполняет операции админки над job.
type Jobs struct {
	store JobStore
}

// NewJobs собирает use case поверх хранилища.
func NewJobs(store JobStore) *Jobs {
	return &Jobs{store: store}
}

// List возвращает задачи, подходящие под фильтр, от новых к старым.
func (s *Jobs) List(ctx context.Context, filter Filter) ([]Job, error) {
	items, err := s.store.List(ctx, filter)
	if err != nil {
		return nil, failJob(ctx, "list", uuid.Nil, uuid.Nil, err, "")
	}
	items = applyFilter(items, filter)
	sortJobs(items)
	for i := range items {
		items[i] = normalizeJob(items[i])
	}
	slog.Info("ops", "op", "list", "trace_id", httpx.TraceID(ctx), "count", len(items))
	return items, nil
}

// Get возвращает задачу и её шаги.
func (s *Jobs) Get(ctx context.Context, id uuid.UUID) (Job, error) {
	job, err := s.store.Get(ctx, id)
	if err != nil {
		return Job{}, failJob(ctx, "get", id, uuid.Nil, err, "")
	}
	job = normalizeJob(job)
	slog.Info("ops", "op", "get", "trace_id", httpx.TraceID(ctx), "job_id", job.ID.String(), "service_id", job.ServiceID.String(), "kind", job.Kind, "status", job.Status)
	return job, nil
}

// Retry переводит failed в queued, увеличивает attempt и пишет outbox job.{kind}.
func (s *Jobs) Retry(ctx context.Context, id uuid.UUID, traceID string) (Job, error) {
	traceID = normalizeTrace(ctx, traceID)
	job, err := s.store.Retry(ctx, id, traceID, decideRetry(traceID))
	if err != nil {
		return Job{}, failJob(ctx, "retry", id, uuid.Nil, err, "")
	}
	job = normalizeJob(job)
	slog.Info("ops", "op", "retry", "trace_id", traceID, "job_id", job.ID.String(), "service_id", job.ServiceID.String(), "kind", job.Kind, "status", job.Status, "attempt", job.Attempt)
	return job, nil
}

// ReanalyzeService ставит новый job reanalyze, если активного ещё нет.
func (s *Jobs) ReanalyzeService(ctx context.Context, serviceID uuid.UUID, traceID string) (Accepted, error) {
	return s.spawn(ctx, SpawnRequest{ServiceID: &serviceID, Kind: kindReanalyze}, traceID, "Активный реанализ уже есть")
}

// ReanalyzeJob ставит reanalyze сервиса, которому принадлежит job.
func (s *Jobs) ReanalyzeJob(ctx context.Context, jobID uuid.UUID, traceID string) (Accepted, error) {
	return s.spawn(ctx, SpawnRequest{JobID: &jobID, Kind: kindReanalyze}, traceID, "Активный реанализ уже есть")
}

// Diagnose ставит job diagnose, если активного диагноза ещё нет.
func (s *Jobs) Diagnose(ctx context.Context, jobID uuid.UUID, traceID string) (Accepted, error) {
	return s.spawn(ctx, SpawnRequest{JobID: &jobID, Kind: kindDiagnose}, traceID, "Активный диагноз уже есть")
}

// Cancel переводит batching или queued в cancelled и снимает job_commit.
func (s *Jobs) Cancel(ctx context.Context, id uuid.UUID) (Job, error) {
	job, err := s.store.Cancel(ctx, id, decideCancel)
	if err != nil {
		return Job{}, failJob(ctx, "cancel", id, uuid.Nil, err, "")
	}
	job = normalizeJob(job)
	slog.Info("ops", "op", "cancel", "trace_id", httpx.TraceID(ctx), "job_id", job.ID.String(), "service_id", job.ServiceID.String(), "status", job.Status)
	return job, nil
}

func (s *Jobs) spawn(ctx context.Context, req SpawnRequest, traceID, conflict string) (Accepted, error) {
	traceID = normalizeTrace(ctx, traceID)
	accepted, err := s.store.Spawn(ctx, req, decideSpawn(req.Kind, traceID))
	if err != nil {
		jobID := uuid.Nil
		serviceID := uuid.Nil
		if req.JobID != nil {
			jobID = *req.JobID
		}
		if req.ServiceID != nil {
			serviceID = *req.ServiceID
		}
		return Accepted{}, failJob(ctx, req.Kind, jobID, serviceID, err, conflict)
	}
	slog.Info("ops", "op", req.Kind, "trace_id", traceID, "job_id", accepted.JobID.String(), "service_id", accepted.ServiceID.String(), "status", accepted.Status)
	return accepted, nil
}

func decideRetry(traceID string) func(Job) (Decision, error) {
	return func(current Job) (Decision, error) {
		if current.Status != statusFailed {
			return Decision{}, errNotRetryable
		}
		if current.Attempt >= maxAttempt {
			return Decision{}, errAttemptsSpent
		}
		next := current
		next.Status = statusQueued
		next.Attempt++
		next.ErrorCode = nil
		cmd, err := commandOf(next, traceID)
		if err != nil {
			return Decision{}, err
		}
		return Decision{Job: next, Command: &cmd}, nil
	}
}

func decideSpawn(kind, traceID string) func(SpawnView) (Decision, error) {
	return func(view SpawnView) (Decision, error) {
		if view.FromJob && !view.FoundJob {
			return Decision{}, errJobNotFound
		}
		if !view.FoundService || !view.Live {
			return Decision{}, errServiceNotFound
		}
		if view.Active {
			return Decision{}, errConflict
		}
		job := Job{
			ID:        uuid.New(),
			ServiceID: view.Service.ID,
			TenantID:  view.Service.TenantID,
			Kind:      kind,
			Status:    statusQueued,
			Attempt:   1,
			Steps:     []Step{},
		}
		cmd, err := commandOf(job, traceID)
		if err != nil {
			return Decision{}, err
		}
		return Decision{Job: job, Command: &cmd}, nil
	}
}

func decideCancel(current Job) (Decision, error) {
	if current.Status != statusBatching && current.Status != statusQueued {
		return Decision{}, errNotCancellable
	}
	next := current
	next.Status = statusCancelled
	return Decision{Job: next, DropCommits: true}, nil
}

func applyFilter(items []Job, filter Filter) []Job {
	out := make([]Job, 0, len(items))
	for _, item := range items {
		if filter.ServiceID != nil && item.ServiceID != *filter.ServiceID {
			continue
		}
		if filter.Status != "" && item.Status != filter.Status {
			continue
		}
		out = append(out, item)
	}
	return out
}

func sortJobs(items []Job) {
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].CreatedAt.After(items[j].CreatedAt)
		}
		return bytes.Compare(items[i].ID[:], items[j].ID[:]) > 0
	})
}

func normalizeJob(job Job) Job {
	if job.Steps == nil {
		job.Steps = []Step{}
	} else {
		job.Steps = append([]Step(nil), job.Steps...)
	}
	sort.SliceStable(job.Steps, func(i, j int) bool {
		left := stepRank(job.Steps[i].Code)
		right := stepRank(job.Steps[j].Code)
		if left != right {
			return left < right
		}
		return job.Steps[i].Code < job.Steps[j].Code
	})
	return job
}

func stepRank(code string) int {
	switch code {
	case "project_map":
		return 0
	case "modules":
		return 1
	case "api":
		return 2
	case "integrations":
		return 3
	case "documentation":
		return 4
	case "chunks":
		return 5
	default:
		return 6
	}
}

func isActive(status string) bool {
	switch status {
	case statusBatching, statusQueued, statusRunning, statusWaiting:
		return true
	default:
		return false
	}
}

func normalizeTrace(ctx context.Context, traceID string) string {
	traceID = strings.TrimSpace(traceID)
	if traceID == "" {
		traceID = strings.TrimSpace(httpx.TraceID(ctx))
	}
	if traceID == "" {
		return uuid.NewString()
	}
	return traceID
}

func failJob(ctx context.Context, op string, jobID, serviceID uuid.UUID, err error, conflict string) error {
	mapped := mapJobErr(err, conflict)
	attrs := []any{"op", op, "trace_id", httpx.TraceID(ctx), "code", jobCode(mapped)}
	if jobID != uuid.Nil {
		attrs = append(attrs, "job_id", jobID.String())
	}
	if serviceID != uuid.Nil {
		attrs = append(attrs, "service_id", serviceID.String())
	}
	slog.Warn("ops", attrs...)
	return mapped
}

func mapJobErr(err error, conflict string) error {
	var domain *httpx.Error
	if errors.As(err, &domain) && domain != nil {
		return domain
	}
	switch {
	case errors.Is(err, errJobNotFound):
		return httpx.NewError("JOB_NOT_FOUND", "Задача не найдена", nil)
	case errors.Is(err, errServiceNotFound):
		return httpx.NewError("SERVICE_NOT_FOUND", "Сервис не найден", nil)
	case errors.Is(err, errNotRetryable):
		return httpx.NewError("JOB_NOT_RETRYABLE", "Повторить можно только failed job", nil)
	case errors.Is(err, errAttemptsSpent):
		return httpx.NewError("JOB_NOT_RETRYABLE", "Попытки задачи исчерпаны", nil)
	case errors.Is(err, errNotCancellable):
		return httpx.NewError("JOB_NOT_CANCELLABLE", "Отменить можно только batching или queued", nil)
	case errors.Is(err, errConflict):
		if strings.TrimSpace(conflict) == "" {
			conflict = "Конфликт"
		}
		return httpx.NewError("CONFLICT", conflict, nil)
	default:
		return httpx.NewError("INTERNAL", "", nil)
	}
}

func jobCode(err error) string {
	var domain *httpx.Error
	if errors.As(err, &domain) && domain != nil {
		return domain.Code
	}
	return ""
}
