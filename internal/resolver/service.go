// Package resolver связывает заглушки с сервисами по алиасу, отпечатку и топику.
package resolver

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/httpx"
)

// Store читает снимок и записывает результат прохода. Правил сопоставления здесь нет.
type Store interface {
	Load(ctx context.Context) (World, error)
	Claim(ctx context.Context, msg Message) (Decision, error)
	Apply(ctx context.Context, jobID uuid.UUID, delta Delta) (bool, error)
	Heartbeat(ctx context.Context, jobID uuid.UUID) error
	Link(ctx context.Context, nodeID, serviceID uuid.UUID) (int, error)
	List(ctx context.Context) ([]StubView, error)
}

// Service это use case резолвера и ручной связки заглушки.
type Service struct {
	store Store
}

// NewService собирает use case поверх хранилища.
func NewService(store Store) *Service {
	return &Service{store: store}
}

// Claim переводит job.resolve в running и ставит heartbeat.
func (s *Service) Claim(ctx context.Context, msg Message) (Decision, error) {
	decision, err := s.store.Claim(ctx, msg)
	if err != nil {
		slog.Error("resolver", "op", "claim", "job_id", msg.JobID.String(), "err", err.Error())
		return DecisionSkip, err
	}
	return decision, nil
}

// Execute повторяет проход, пока у job стоит rerun_requested, затем завершает его.
func (s *Service) Execute(ctx context.Context, msg Message) error {
	slog.Info("resolver", "op", "run", "job_id", msg.JobID.String(), "service_id", msg.ServiceID.String(), "trace_id", msg.TraceID)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		world, err := s.store.Load(ctx)
		if err != nil {
			slog.Error("resolver", "op", "load", "job_id", msg.JobID.String(), "err", err.Error())
			return err
		}
		again, err := s.store.Apply(ctx, msg.JobID, Plan(world, msg.ServiceID))
		if err != nil {
			slog.Error("resolver", "op", "apply", "job_id", msg.JobID.String(), "err", err.Error())
			return err
		}
		if !again {
			return nil
		}
	}
}

// Run забирает job и выполняет его. Так тесты и прямой вызов проходят оба шага.
func (s *Service) Run(ctx context.Context, msg Message) error {
	decision, err := s.Claim(ctx, msg)
	if err != nil {
		return err
	}
	if decision != DecisionRun {
		return nil
	}
	return s.Execute(ctx, msg)
}

// Heartbeat обновляет heartbeat_at у running job.
func (s *Service) Heartbeat(ctx context.Context, jobID uuid.UUID) error {
	if err := s.store.Heartbeat(ctx, jobID); err != nil {
		slog.Error("resolver", "op", "heartbeat", "job_id", jobID.String(), "err", err.Error())
		return err
	}
	return nil
}

// Link перенаправляет интеграции заглушки на выбранный сервис и не меняет уверенность.
func (s *Service) Link(ctx context.Context, nodeID, serviceID uuid.UUID) (int, error) {
	linked, err := s.store.Link(ctx, nodeID, serviceID)
	if err != nil {
		if errors.Is(err, ErrStubNotFound) {
			return 0, httpx.NewError("STUB_NOT_FOUND", "", nil)
		}
		if errors.Is(err, ErrServiceNotFound) {
			return 0, httpx.NewError("SERVICE_NOT_FOUND", "", nil)
		}
		slog.Error("resolver", "op", "link", "trace_id", httpx.TraceID(ctx), "err", err.Error())
		return 0, httpx.NewError("INTERNAL", "", nil)
	}
	slog.Info("resolver", "op", "link", "trace_id", httpx.TraceID(ctx), "node_id", nodeID.String(), "service_id", serviceID.String(), "linked", linked)
	return linked, nil
}

// List возвращает узлы kind=stub.
func (s *Service) List(ctx context.Context) ([]StubView, error) {
	items, err := s.store.List(ctx)
	if err != nil {
		slog.Error("resolver", "op", "list", "trace_id", httpx.TraceID(ctx), "err", err.Error())
		return nil, httpx.NewError("INTERNAL", "", nil)
	}
	if items == nil {
		items = []StubView{}
	}
	slog.Info("resolver", "op", "list", "trace_id", httpx.TraceID(ctx), "count", len(items))
	return items, nil
}
