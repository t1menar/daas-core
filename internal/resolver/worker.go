package resolver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/platform/rabbit"
)

// Delivery это тело job.resolve и подтверждение брокеру.
type Delivery struct {
	Body []byte
	Ack  func() error
	Nack func(requeue bool) error
}

// Runner выполняет job после подтверждения сообщения.
type Runner interface {
	Claim(ctx context.Context, msg Message) (Decision, error)
	Execute(ctx context.Context, msg Message) error
	Heartbeat(ctx context.Context, jobID uuid.UUID) error
}

// Consumer читает q.resolve, пока контекст не отменён.
type Consumer interface {
	Consume(ctx context.Context, fn func(context.Context, Delivery) error) error
}

// Worker потребляет job.resolve с prefetch 4.
type Worker struct {
	runner   Runner
	consumer Consumer
	logger   *slog.Logger
	backoff  time.Duration
	interval time.Duration
}

// NewWorker собирает потребителя. Пауза чтения и heartbeat берутся из ADR-0028.
func NewWorker(runner Runner, consumer Consumer, logger *slog.Logger) *Worker {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	return &Worker{runner: runner, consumer: consumer, logger: logger, backoff: time.Second, interval: 15 * time.Second}
}

// SetBackoff меняет паузу после обрыва чтения.
func (w *Worker) SetBackoff(backoff time.Duration) {
	if backoff > 0 {
		w.backoff = backoff
	}
}

// SetHeartbeat меняет период heartbeat. Ноль и отрицательное значение не применяются.
func (w *Worker) SetHeartbeat(interval time.Duration) {
	if interval > 0 {
		w.interval = interval
	}
}

// Handle подтверждает сообщение после записи running и затем считает цели.
func (w *Worker) Handle(ctx context.Context, delivery Delivery) error {
	msg, err := ParseMessage(delivery.Body)
	if err != nil {
		w.logger.Error("resolve отклонён", "bytes", len(delivery.Body))
		return nack(delivery, false)
	}
	decision, err := w.runner.Claim(ctx, msg)
	if err != nil {
		w.logger.Error("resolve не начат", "job_id", msg.JobID.String(), "err", err.Error())
		return nack(delivery, true)
	}
	if decision != DecisionRun {
		w.logger.Info("resolve пропуск", "job_id", msg.JobID.String(), "trace_id", msg.TraceID)
		return ack(delivery)
	}
	if err := ack(delivery); err != nil {
		return err
	}
	beatCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go w.beat(beatCtx, msg.JobID)
	if err := w.runner.Execute(ctx, msg); err != nil {
		w.logger.Error("resolve не завершён", "job_id", msg.JobID.String(), "service_id", msg.ServiceID.String(), "err", err.Error())
		return nil
	}
	w.logger.Info("resolve завершён", "job_id", msg.JobID.String(), "service_id", msg.ServiceID.String(), "trace_id", msg.TraceID)
	return nil
}

// Run читает очередь, пока контекст не отменён. Обрыв чтения повторяется после паузы.
func (w *Worker) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := w.consumer.Consume(ctx, w.Handle)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			w.logger.Error("чтение q.resolve", "err", err.Error())
		}
		timer := time.NewTimer(w.backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (w *Worker) beat(ctx context.Context, jobID uuid.UUID) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := w.runner.Heartbeat(ctx, jobID); err != nil && ctx.Err() == nil {
				w.logger.Error("resolve heartbeat", "job_id", jobID.String(), "err", err.Error())
			}
		}
	}
}

func ack(delivery Delivery) error {
	if delivery.Ack == nil {
		return nil
	}
	return delivery.Ack()
}

func nack(delivery Delivery, requeue bool) error {
	if delivery.Nack == nil {
		return nil
	}
	return delivery.Nack(requeue)
}

// ParseMessage разбирает ResolveJob. Лишние поля и попытка вне 1..5 отклоняются.
func ParseMessage(body []byte) (Message, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var raw struct {
		JobID     *string `json:"job_id"`
		ServiceID *string `json:"service_id"`
		Attempt   *int    `json:"attempt"`
		TraceID   *string `json:"trace_id"`
	}
	if err := dec.Decode(&raw); err != nil {
		return Message{}, err
	}
	var tail struct{}
	if err := dec.Decode(&tail); !errors.Is(err, io.EOF) {
		return Message{}, errors.New("лишние данные")
	}
	if raw.JobID == nil || raw.ServiceID == nil || raw.Attempt == nil || raw.TraceID == nil {
		return Message{}, errors.New("неполное сообщение")
	}
	if *raw.Attempt < 1 || *raw.Attempt > 5 {
		return Message{}, errors.New("попытка вне диапазона")
	}
	jobID, err := uuid.Parse(*raw.JobID)
	if err != nil {
		return Message{}, err
	}
	serviceID, err := uuid.Parse(*raw.ServiceID)
	if err != nil {
		return Message{}, err
	}
	return Message{JobID: jobID, ServiceID: serviceID, Attempt: *raw.Attempt, TraceID: *raw.TraceID}, nil
}

type rabbitConsumer struct {
	client *rabbit.Client
}

// NewRabbitConsumer подключает воркер к очереди q.resolve.
func NewRabbitConsumer(client *rabbit.Client) Consumer {
	return rabbitConsumer{client: client}
}

func (r rabbitConsumer) Consume(ctx context.Context, fn func(context.Context, Delivery) error) error {
	return r.client.ConsumeResolve(ctx, func(ctx context.Context, delivery rabbit.Delivery) error {
		return fn(ctx, Delivery{Body: delivery.Body, Ack: delivery.Ack, Nack: delivery.Nack})
	})
}
