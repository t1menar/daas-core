// Package outbox публикует сообщения таблицы outbox в брокер.
package outbox

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	defaultBatch    = 50
	maxAttempts     = 5
	defaultInterval = time.Second
	listenChannel   = "outbox"
	jobAggregate    = "job"
	publishFailed   = "OUTBOX_PUBLISH_FAILED"
)

// Message это одно брокерное сообщение. Expiration пустой, если паузы нет.
type Message struct {
	Exchange   string
	RoutingKey string
	Body       []byte
	Expiration string
}

// Publisher отправляет сообщение в брокер. Реализацию даёт платформенный клиент.
type Publisher interface {
	Publish(ctx context.Context, msg Message) error
}

// Result это итог одного цикла: сколько строк опубликовано, отложено и закрыто как failed.
type Result struct {
	Published int
	Retried   int
	Failed    int
}

// Dispatcher единственный публикатор доменных событий. Чужой процесс строки outbox в брокер не отправляет.
type Dispatcher struct {
	dsn      string
	pub      Publisher
	logger   *slog.Logger
	limit    int
	interval time.Duration
}

// New собирает диспетчер. Пачка 50 строк, цикл раз в секунду и по NOTIFY outbox.
func New(dsn string, pub Publisher, logger *slog.Logger) *Dispatcher {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	return &Dispatcher{
		dsn:      dsn,
		pub:      pub,
		logger:   logger,
		limit:    defaultBatch,
		interval: defaultInterval,
	}
}

// SetInterval меняет паузу цикла. Неположительное значение оставляет прежний интервал.
func (d *Dispatcher) SetInterval(interval time.Duration) {
	if interval > 0 {
		d.interval = interval
	}
}

// SetLimit меняет размер пачки. Неположительное значение оставляет прежний предел.
func (d *Dispatcher) SetLimit(limit int) {
	if limit > 0 {
		d.limit = limit
	}
}

// Run читает pending, пока контекст не отменён. Полная пачка без ошибок публикуется сразу ещё раз.
func (d *Dispatcher) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	wake := make(chan struct{}, 1)
	go d.serveListen(ctx, wake)
	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		result, err := d.DispatchOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			d.logger.Error("публикация outbox", "err", err.Error())
		} else if result.Retried == 0 && result.Failed == 0 && result.Published == d.limit {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		case <-wake:
		}
	}
}

// DispatchOnce блокирует до 50 готовых брокерных строк и публикует их.
func (d *Dispatcher) DispatchOnce(ctx context.Context) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	conn, err := pgx.Connect(ctx, d.dsn)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, redact(d.dsn, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, redact(d.dsn, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		SELECT id, exchange, routing_key, payload, expiration_ms, attempts, aggregate_type, aggregate_id::text
		FROM outbox
		WHERE state = 'pending'
		  AND routing_key IS NOT NULL
		  AND available_at <= now()
		ORDER BY available_at, id
		LIMIT $1
		FOR UPDATE SKIP LOCKED
	`, d.limit)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, redact(d.dsn, err)
	}
	batch := make([]brokerRow, 0, d.limit)
	for rows.Next() {
		var item brokerRow
		if err := rows.Scan(
			&item.ID, &item.Exchange, &item.RoutingKey, &item.Payload,
			&item.ExpirationMS, &item.Attempts, &item.AggregateType, &item.AggregateID,
		); err != nil {
			rows.Close()
			if ctx.Err() != nil {
				return Result{}, ctx.Err()
			}
			return Result{}, redact(d.dsn, err)
		}
		batch = append(batch, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, redact(d.dsn, err)
	}
	rows.Close()
	if len(batch) == 0 {
		return Result{}, nil
	}

	var result Result
	for _, item := range batch {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		msg := Message{
			Exchange:   item.Exchange,
			RoutingKey: item.RoutingKey,
			Body:       item.Payload,
		}
		if item.ExpirationMS != nil {
			msg.Expiration = strconv.Itoa(int(*item.ExpirationMS))
		}
		if err := d.pub.Publish(ctx, msg); err != nil {
			if ctx.Err() != nil {
				return Result{}, ctx.Err()
			}
			next := item.Attempts + 1
			if next > maxAttempts {
				next = maxAttempts
			}
			if next >= maxAttempts {
				if err := d.markFailed(ctx, tx, item, next); err != nil {
					return Result{}, err
				}
				result.Failed++
				d.logger.Error("публикация outbox исчерпала попытки", "outbox_id", item.ID, "attempts", next, "routing_key", item.RoutingKey)
				continue
			}
			if err := d.markRetry(ctx, tx, item.ID, next); err != nil {
				return Result{}, err
			}
			result.Retried++
			d.logger.Error("публикация outbox отложена", "outbox_id", item.ID, "attempts", next, "routing_key", item.RoutingKey)
			continue
		}
		if err := d.markPublished(ctx, tx, item.ID); err != nil {
			return Result{}, err
		}
		result.Published++
		d.logger.Info("outbox опубликован", "outbox_id", item.ID, "exchange", item.Exchange, "routing_key", item.RoutingKey)
	}
	if err := tx.Commit(ctx); err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, redact(d.dsn, err)
	}
	return result, nil
}

func (d *Dispatcher) markPublished(ctx context.Context, tx pgx.Tx, id int64) error {
	if _, err := tx.Exec(ctx, `
		UPDATE outbox
		SET state = 'published', published_at = clock_timestamp()
		WHERE id = $1 AND state = 'pending'
	`, id); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return redact(d.dsn, err)
	}
	return nil
}

func (d *Dispatcher) markRetry(ctx context.Context, tx pgx.Tx, id int64, attempts int) error {
	if _, err := tx.Exec(ctx, `
		UPDATE outbox
		SET attempts = $2, available_at = clock_timestamp()
		WHERE id = $1 AND state = 'pending'
	`, id, attempts); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return redact(d.dsn, err)
	}
	return nil
}

func (d *Dispatcher) markFailed(ctx context.Context, tx pgx.Tx, item brokerRow, attempts int) error {
	if _, err := tx.Exec(ctx, `
		UPDATE outbox
		SET state = 'failed', attempts = $2
		WHERE id = $1 AND state = 'pending'
	`, item.ID, attempts); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return redact(d.dsn, err)
	}
	if item.AggregateType != jobAggregate {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE job
		SET status = 'failed',
		    error_code = $2,
		    error_message = 'Публикация outbox исчерпала попытки',
		    finished_at = clock_timestamp()
		WHERE id = $1::uuid AND status = 'queued'
	`, item.AggregateID, publishFailed); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return redact(d.dsn, err)
	}
	return nil
}

func (d *Dispatcher) serveListen(ctx context.Context, wake chan<- struct{}) {
	for {
		if ctx.Err() != nil {
			return
		}
		err := d.listen(ctx, wake)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			d.logger.Error("подписка outbox", "err", redact(d.dsn, err).Error())
		}
		timer := time.NewTimer(d.interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (d *Dispatcher) listen(ctx context.Context, wake chan<- struct{}) error {
	conn, err := pgx.Connect(ctx, d.dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "LISTEN "+listenChannel); err != nil {
		return err
	}
	for {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

type brokerRow struct {
	ID            int64
	Exchange      string
	RoutingKey    string
	Payload       []byte
	ExpirationMS  *int32
	Attempts      int
	AggregateType string
	AggregateID   string
}

func redact(dsn string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	msg := err.Error()
	parsed, parseErr := url.Parse(dsn)
	msg = strings.ReplaceAll(msg, dsn, "redacted")
	if parseErr == nil {
		msg = strings.ReplaceAll(msg, parsed.String(), "redacted")
		if parsed.User != nil {
			if password, ok := parsed.User.Password(); ok && password != "" {
				msg = strings.ReplaceAll(msg, password, "redacted")
				msg = strings.ReplaceAll(msg, url.QueryEscape(password), "redacted")
			}
			msg = strings.ReplaceAll(msg, parsed.User.String(), "redacted")
		}
	}
	return errors.New(msg)
}
