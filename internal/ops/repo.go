package ops

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

var errStore = errors.New("не удалось записать DLQ")

// Repo пишет dlq_message и consumer_inbox ролью daas_core.
type Repo struct {
	dsn string
}

// NewRepo сохраняет DSN. Подключение открывается на вызов.
func NewRepo(dsn string) *Repo {
	return &Repo{dsn: dsn}
}

// Save в одной транзакции пишет inbox. Повтор message_id не создаёт вторую строку dlq_message.
func (r *Repo) Save(ctx context.Context, row DLQRow) (bool, error) {
	conn, err := pgx.Connect(ctx, r.dsn)
	if err != nil {
		return false, r.fail(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, r.fail(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		INSERT INTO consumer_inbox (consumer, message_id)
		VALUES ('dlq-ingest', $1)
		ON CONFLICT DO NOTHING
	`, row.MessageID)
	if err != nil {
		return false, r.fail(err)
	}
	if tag.RowsAffected() == 0 {
		if err := tx.Commit(ctx); err != nil {
			return false, r.fail(err)
		}
		return false, nil
	}
	var jobID any
	if row.JobID != nil {
		jobID = row.JobID.String()
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO dlq_message (queue_name, routing_key, payload, error_message, attempts, job_id)
		VALUES (
			$1, $2, $3::jsonb, $4, $5,
			(SELECT id FROM job WHERE id = $6::uuid)
		)
	`, row.QueueName, row.RoutingKey, string(row.Payload), row.ErrorMessage, row.Attempts, jobID); err != nil {
		return false, r.fail(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, r.fail(err)
	}
	return true, nil
}

func (r *Repo) fail(err error) error {
	if err == nil {
		return nil
	}
	return errStore
}
