package ops

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/t1menar/daas-core/internal/platform/rabbit"
)

// Delivery это тело из q.dlq и подтверждение брокеру.
type Delivery struct {
	Body []byte
	Ack  func() error
	Nack func(requeue bool) error
}

// Consumer читает очередь, пока обработчик не вернёт ошибку или контекст не отменят.
type Consumer interface {
	Consume(ctx context.Context, fn func(context.Context, Delivery) error) error
}

// Worker принимает q.dlq и пишет dlq_message.
type Worker struct {
	svc      *Service
	consumer Consumer
	logger   *slog.Logger
	backoff  time.Duration
}

// NewWorker собирает приёмник. Пауза перед повторным чтением по умолчанию одна секунда.
func NewWorker(svc *Service, consumer Consumer, logger *slog.Logger) *Worker {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	return &Worker{svc: svc, consumer: consumer, logger: logger, backoff: time.Second}
}

// SetBackoff меняет паузу после обрыва чтения.
func (w *Worker) SetBackoff(backoff time.Duration) {
	if backoff > 0 {
		w.backoff = backoff
	}
}

// Handle пишет одну доставку. Постоянная ошибка не возвращает сообщение в очередь.
func (w *Worker) Handle(ctx context.Context, delivery Delivery) error {
	result, err := w.svc.Ingest(ctx, delivery.Body)
	if err != nil {
		if IsPermanent(err) {
			w.logger.Error("dlq отклонён", "err", err.Error(), "bytes", len(delivery.Body))
			if delivery.Nack == nil {
				return err
			}
			return delivery.Nack(false)
		}
		w.logger.Error("dlq не записан", "err", err.Error(), "bytes", len(delivery.Body))
		if delivery.Nack == nil {
			return err
		}
		return delivery.Nack(true)
	}
	if result.Created {
		w.logger.Info("dlq записан", "message_id", result.MessageID)
	} else {
		w.logger.Info("dlq повтор", "message_id", result.MessageID)
	}
	if delivery.Ack == nil {
		return nil
	}
	return delivery.Ack()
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
			w.logger.Error("чтение q.dlq", "err", err.Error())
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

type rabbitConsumer struct {
	client *rabbit.Client
}

// NewRabbitConsumer подключает приёмник к клиенту RabbitMQ.
func NewRabbitConsumer(client *rabbit.Client) Consumer {
	return rabbitConsumer{client: client}
}

func (r rabbitConsumer) Consume(ctx context.Context, fn func(context.Context, Delivery) error) error {
	return r.client.ConsumeDLQ(ctx, func(ctx context.Context, delivery rabbit.Delivery) error {
		return fn(ctx, Delivery{Body: delivery.Body, Ack: delivery.Ack, Nack: delivery.Nack})
	})
}
