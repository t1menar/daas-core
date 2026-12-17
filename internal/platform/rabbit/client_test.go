package rabbit_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/t1menar/daas-core/internal/platform/rabbit"
)

func TestPingHidesPassword(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := rabbit.Ping(ctx, "amqp://daas:pwrabbit@127.0.0.1:1/", 30*time.Second)
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if strings.Contains(err.Error(), "pwrabbit") {
		t.Fatalf("пароль в ошибке: %s", err.Error())
	}
}

func TestPingCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	err := rabbit.Ping(ctx, "amqp://daas:pwrabbit@192.0.2.1:5672/", time.Second)
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if time.Since(start) > time.Second {
		t.Fatal("отменённый контекст не остановил подключение")
	}
	if strings.Contains(err.Error(), "pwrabbit") {
		t.Fatalf("пароль в ошибке: %s", err.Error())
	}
}
