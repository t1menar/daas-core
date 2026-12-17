package ops

import (
	"context"
	"time"

	"github.com/google/uuid"
)

const (
	kindInit      = "init"
	kindUpdate    = "update"
	kindIndex     = "index"
	kindResolve   = "resolve"
	kindReanalyze = "reanalyze"
	kindDiagnose  = "diagnose"

	statusBatching  = "batching"
	statusQueued    = "queued"
	statusRunning   = "running"
	statusWaiting   = "waiting_llm"
	statusSucceeded = "succeeded"
	statusFailed    = "failed"
	statusCancelled = "cancelled"

	maxAttempt   = 5
	exchangeJobs = "daas.jobs"
	embeddingBGE = "bge_m3"
)

// Job это строка задачи для списка, карточки и команд.
type Job struct {
	ID                  uuid.UUID
	ServiceID           uuid.UUID
	TenantID            uuid.UUID
	Kind                string
	Status              string
	BaseSHA             *string
	HeadSHA             *string
	Attempt             int
	ForceFullReanalysis bool
	ErrorCode           *string
	ErrorMessage        *string
	TokenUsage          int
	DiagnoseReport      []byte
	Steps               []Step
	Commits             []string
	PriorPayload        []byte
	CreatedAt           time.Time
}

// Step это один шаг job.
type Step struct {
	Code      string
	Status    string
	ErrorCode *string
}

// Filter это query списка. Пустые поля не режут выборку.
type Filter struct {
	ServiceID *uuid.UUID
	Status    string
}

// Command это брокерная строка outbox без паузы.
type Command struct {
	Exchange   string
	RoutingKey string
	Payload    []byte
	JobID      uuid.UUID
	ServiceID  uuid.UUID
	TenantID   uuid.UUID
}

// Decision это решение use case внутри уже открытой транзакции.
type Decision struct {
	Job         Job
	Command     *Command
	DropCommits bool
}

// ServiceRef это живые поля сервиса, нужные новой задаче.
type ServiceRef struct {
	ID                 uuid.UUID
	TenantID           uuid.UUID
	TargetBranch       string
	TargetBranchSource string
}

// SpawnView это снимок сервиса под блокировкой строки.
type SpawnView struct {
	FromJob      bool
	FoundJob     bool
	FoundService bool
	Live         bool
	Service      ServiceRef
	Active       bool
}

// SpawnRequest указывает, откуда создать задачу и какого она вида.
type SpawnRequest struct {
	JobID     *uuid.UUID
	ServiceID *uuid.UUID
	Kind      string
}

// Accepted это ответ 202 на новую задачу.
type Accepted struct {
	ServiceID          uuid.UUID
	JobID              uuid.UUID
	TargetBranch       string
	TargetBranchSource string
	Status             string
}

// JobStore хранит задачи. Правила статуса остаются в use case.
type JobStore interface {
	List(ctx context.Context, filter Filter) ([]Job, error)
	Get(ctx context.Context, id uuid.UUID) (Job, error)
	Retry(ctx context.Context, id uuid.UUID, traceID string, decide func(Job) (Decision, error)) (Job, error)
	Spawn(ctx context.Context, req SpawnRequest, decide func(SpawnView) (Decision, error)) (Accepted, error)
	Cancel(ctx context.Context, id uuid.UUID, decide func(Job) (Decision, error)) (Job, error)
}
