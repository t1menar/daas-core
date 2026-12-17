package rabbit_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/t1menar/daas-core/internal/platform/rabbit"
)

func TestPublishHidesPassword(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	client := rabbit.NewClient("amqp://daas:pwrabbit@127.0.0.1:1/", time.Second)
	err := client.Publish(ctx, rabbit.Message{
		Exchange:   "daas.jobs",
		RoutingKey: "job.init",
		Body:       []byte(`{}`),
	})
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if strings.Contains(err.Error(), "pwrabbit") || strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Fatalf("адрес или пароль в ошибке: %s", err.Error())
	}
}

func TestConsumeResolveStopsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := rabbit.NewClient("amqp://daas:pwrabbit@127.0.0.1:1/", time.Second)
	start := time.Now()
	err := client.ConsumeResolve(ctx, func(context.Context, rabbit.Delivery) error { return nil })
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if time.Since(start) > time.Second {
		t.Fatal("отменённый контекст не остановил приём")
	}
	if strings.Contains(err.Error(), "pwrabbit") {
		t.Fatalf("пароль в ошибке: %s", err.Error())
	}
}

func TestConsumeDLQStopsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := rabbit.NewClient("amqp://daas:pwrabbit@127.0.0.1:1/", time.Second)
	start := time.Now()
	err := client.ConsumeDLQ(ctx, func(context.Context, rabbit.Delivery) error { return nil })
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if time.Since(start) > time.Second {
		t.Fatal("отменённый контекст не остановил приём")
	}
	if strings.Contains(err.Error(), "pwrabbit") {
		t.Fatalf("пароль в ошибке: %s", err.Error())
	}
}
