package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

var errUnavailable = errors.New("postgres: недоступен")

// Ping выполняет SELECT 1. Текст ошибки не содержит DSN.
func Ping(ctx context.Context, dsn string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return errUnavailable
	}
	defer func() {
		_ = conn.Close(ctx)
	}()
	var one int
	if err := conn.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil || one != 1 {
		return errUnavailable
	}
	return nil
}
