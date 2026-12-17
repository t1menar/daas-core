package ops_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/t1menar/daas-core/internal/ops"
)

func TestHandleAcksCreatedAndDuplicate(t *testing.T) {
	repo := &scriptRepo{}
	var buf bytes.Buffer
	worker := ops.NewWorker(ops.NewService(repo), blockConsumer{}, testLog(&buf))
	body := []byte(`{"origin_routing_key":"job.diagnose","attempt":4,"error_message":"таймаут","message":{}}`)
	acked := 0
	delivery := func() ops.Delivery {
		return ops.Delivery{
			Body: body,
			Ack: func() error {
				acked++
				return nil
			},
			Nack: func(bool) error {
				t.Fatal("nack на успехе")
				return nil
			},
		}
	}
	if err := worker.Handle(context.Background(), delivery()); err != nil {
		t.Fatal(err)
	}
	if err := worker.Handle(context.Background(), delivery()); err != nil {
		t.Fatal(err)
	}
	if acked != 2 || len(repo.rows) != 1 {
		t.Fatalf("ack %d строк %d", acked, len(repo.rows))
	}
	if strings.Contains(buf.String(), "таймаут") {
		t.Fatalf("текст ошибки в логе: %s", buf.String())
	}
}

func TestHandleNacksPermanentWithoutRequeue(t *testing.T) {
	worker := ops.NewWorker(ops.NewService(&scriptRepo{}), blockConsumer{}, discardLog())
	var requeue bool
	var called bool
	err := worker.Handle(context.Background(), ops.Delivery{
		Body: []byte(`{`),
		Ack: func() error {
			t.Fatal("ack битого тела")
			return nil
		},
		Nack: func(flag bool) error {
			called = true
			requeue = flag
			return nil
		},
	})
	if err != nil || !called || requeue {
		t.Fatalf("err %v called %v requeue %v", err, called, requeue)
	}
}

func TestHandleNacksTransientWithRequeue(t *testing.T) {
	worker := ops.NewWorker(ops.NewService(&scriptRepo{err: errors.New("postgres")}), blockConsumer{}, discardLog())
	var requeue bool
	err := worker.Handle(context.Background(), ops.Delivery{
		Body: []byte(`{"origin_routing_key":"job.index","attempt":1,"error_message":"сбой","message":{}}`),
		Nack: func(flag bool) error {
			requeue = flag
			return nil
		},
	})
	if err != nil || !requeue {
		t.Fatalf("err %v requeue %v", err, requeue)
	}
}

func TestRunStopsOnCancelledContext(t *testing.T) {
	worker := ops.NewWorker(ops.NewService(&scriptRepo{}), blockConsumer{}, discardLog())
	worker.SetBackoff(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	err := worker.Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ошибка %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("отмена не остановила приёмник")
	}
}

func TestRunRetriesAfterConsumeError(t *testing.T) {
	consumer := &failThenBlock{}
	worker := ops.NewWorker(ops.NewService(&scriptRepo{}), consumer, discardLog())
	worker.SetBackoff(10 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- worker.Run(ctx)
	}()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && consumer.calls.Load() < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	if consumer.calls.Load() < 2 {
		t.Fatalf("повторных чтений %d", consumer.calls.Load())
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ошибка %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("приёмник не остановился")
	}
}

type blockConsumer struct{}

func (blockConsumer) Consume(ctx context.Context, _ func(context.Context, ops.Delivery) error) error {
	<-ctx.Done()
	return ctx.Err()
}

type failThenBlock struct {
	calls atomic.Int32
}

func (f *failThenBlock) Consume(ctx context.Context, _ func(context.Context, ops.Delivery) error) error {
	if f.calls.Add(1) == 1 {
		return errors.New("обрыв")
	}
	<-ctx.Done()
	return ctx.Err()
}

func testLog(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, nil))
}

func discardLog() *slog.Logger {
	return slog.New(slog.NewJSONHandler(bytes.NewBuffer(nil), nil))
}
