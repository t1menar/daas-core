package postgres_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/t1menar/daas-core/internal/platform/postgres"
)

func TestPingHidesPassword(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := postgres.Ping(ctx, "postgres://daas_core:pwcore@127.0.0.1:1/daas?sslmode=disable")
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if strings.Contains(err.Error(), "pwcore") {
		t.Fatalf("пароль в ошибке: %s", err.Error())
	}
}

func TestPingCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	err := postgres.Ping(ctx, "postgres://daas_core:pwcore@192.0.2.1:5432/daas?sslmode=disable")
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if time.Since(start) > time.Second {
		t.Fatal("отменённый контекст не остановил подключение")
	}
	if strings.Contains(err.Error(), "pwcore") {
		t.Fatalf("пароль в ошибке: %s", err.Error())
	}
}
