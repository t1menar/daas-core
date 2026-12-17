package resolver_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/resolver"
)

func TestParseMessageRejectsExtraAndRange(t *testing.T) {
	jobID := uuid.New()
	serviceID := uuid.New()
	body := []byte(`{"job_id":"` + jobID.String() + `","service_id":"` + serviceID.String() + `","attempt":1,"trace_id":"trace-1"}`)
	msg, err := resolver.ParseMessage(body)
	if err != nil || msg.JobID != jobID || msg.ServiceID != serviceID || msg.Attempt != 1 || msg.TraceID != "trace-1" {
		t.Fatalf("разбор %+v %v", msg, err)
	}
	if _, err := resolver.ParseMessage(append(body, []byte(`{"extra":1}`)...)); err == nil {
		t.Fatal("хвост принят")
	}
	if _, err := resolver.ParseMessage([]byte(`{"job_id":"` + jobID.String() + `","service_id":"` + serviceID.String() + `","attempt":1,"trace_id":"t","password":"x"}`)); err == nil {
		t.Fatal("лишнее поле принято")
	}
	if _, err := resolver.ParseMessage([]byte(`{"job_id":"` + jobID.String() + `","service_id":"` + serviceID.String() + `","attempt":6,"trace_id":"t"}`)); err == nil {
		t.Fatal("попытка 6 принята")
	}
	if _, err := resolver.ParseMessage([]byte(`{`)); err == nil {
		t.Fatal("битый json принят")
	}
}

func TestHandleNacksBadBodyAndStoreError(t *testing.T) {
	worker := resolver.NewWorker(&fakeRunner{}, nil, discardLog())
	requeue := false
	called := false
	err := worker.Handle(context.Background(), resolver.Delivery{
		Body: []byte(`{`),
		Nack: func(flag bool) error {
			called = true
			requeue = flag
			return nil
		},
		Ack: func() error {
			t.Fatal("ack битого тела")
			return nil
		},
	})
	if err != nil || !called || requeue {
		t.Fatalf("err %v called %v requeue %v", err, called, requeue)
	}
	runner := &fakeRunner{claimErr: errors.New("postgres")}
	requeue = false
	err = workerWith(runner).Handle(context.Background(), resolver.Delivery{
		Body: validBody(),
		Nack: func(flag bool) error {
			requeue = flag
			return nil
		},
	})
	if err != nil || !requeue {
		t.Fatalf("err %v requeue %v", err, requeue)
	}
}

func TestHandleSkipsWithoutExecute(t *testing.T) {
	runner := &fakeRunner{decision: resolver.DecisionSkip}
	acked := 0
	err := workerWith(runner).Handle(context.Background(), resolver.Delivery{
		Body: validBody(),
		Ack: func() error {
			acked++
			return nil
		},
		Nack: func(bool) error {
			t.Fatal("nack пропуска")
			return nil
		},
	})
	if err != nil || acked != 1 || runner.executed.Load() != 0 {
		t.Fatalf("err %v ack %d exec %d", err, acked, runner.executed.Load())
	}
}

func TestHandleAcksThenHeartbeats(t *testing.T) {
	release := make(chan struct{})
	runner := &fakeRunner{decision: resolver.DecisionRun, release: release}
	worker := workerWith(runner)
	worker.SetHeartbeat(5 * time.Millisecond)
	acked := 0
	done := make(chan error, 1)
	go func() {
		done <- worker.Handle(context.Background(), resolver.Delivery{
			Body: validBody(),
			Ack: func() error {
				acked++
				return nil
			},
		})
	}()
	deadline := time.Now().Add(time.Second)
	for runner.beats.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if runner.beats.Load() == 0 {
		t.Fatal("heartbeat не записан")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if acked != 1 {
		t.Fatalf("ack %d", acked)
	}
	if runner.executed.Load() != 1 {
		t.Fatalf("запусков %d", runner.executed.Load())
	}
}

func TestHandleExecuteErrorStaysAcked(t *testing.T) {
	var buf bytes.Buffer
	runner := &fakeRunner{decision: resolver.DecisionRun, execErr: errors.New("postgres")}
	worker := resolver.NewWorker(runner, nil, slog.New(slog.NewJSONHandler(&buf, nil)))
	err := worker.Handle(context.Background(), resolver.Delivery{Body: validBody(), Ack: func() error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "pwcore") {
		t.Fatalf("секрет в логе %s", buf.String())
	}
	if !strings.Contains(buf.String(), "resolve не завершён") {
		t.Fatalf("лог %s", buf.String())
	}
}

func TestRunStopsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	worker := resolver.NewWorker(&fakeRunner{}, cancelConsumer{}, discardLog())
	if err := worker.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("остановка %v", err)
	}
}

func TestRepoHidesPassword(t *testing.T) {
	repo := resolver.NewRepo("postgres://daas_core:pwcore@127.0.0.1:1/daas?sslmode=disable")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	checks := []error{
		func() error {
			_, err := repo.Claim(ctx, resolver.Message{JobID: uuid.New(), ServiceID: uuid.New(), Attempt: 1})
			return err
		}(),
		repo.Heartbeat(ctx, uuid.New()),
		func() error { _, err := repo.Load(ctx); return err }(),
		func() error { _, err := repo.List(ctx); return err }(),
		func() error { _, err := repo.Link(ctx, uuid.New(), uuid.New()); return err }(),
		func() error { _, err := repo.Apply(ctx, uuid.New(), resolver.Delta{}); return err }(),
	}
	for _, err := range checks {
		if err == nil || strings.Contains(err.Error(), "pwcore") || strings.Contains(err.Error(), "127.0.0.1:1") {
			t.Fatalf("ошибка хранилища %v", err)
		}
	}
}

type fakeRunner struct {
	decision resolver.Decision
	claimErr error
	execErr  error
	release  chan struct{}
	executed atomic.Int32
	beats    atomic.Int32
}

func (f *fakeRunner) Claim(context.Context, resolver.Message) (resolver.Decision, error) {
	return f.decision, f.claimErr
}

func (f *fakeRunner) Execute(ctx context.Context, _ resolver.Message) error {
	f.executed.Add(1)
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return f.execErr
}

func (f *fakeRunner) Heartbeat(context.Context, uuid.UUID) error {
	f.beats.Add(1)
	return nil
}

type cancelConsumer struct{}

func (cancelConsumer) Consume(ctx context.Context, _ func(context.Context, resolver.Delivery) error) error {
	return ctx.Err()
}

func workerWith(runner *fakeRunner) *resolver.Worker {
	return resolver.NewWorker(runner, nil, discardLog())
}

func validBody() []byte {
	return []byte(`{"job_id":"` + uuid.MustParse("00000000-0000-4000-8000-0000000000a1").String() + `","service_id":"` + uuid.MustParse("00000000-0000-4000-8000-0000000000a2").String() + `","attempt":1,"trace_id":"trace-1"}`)
}

func discardLog() *slog.Logger {
	return slog.New(slog.NewJSONHandler(ioDiscard{}, nil))
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }
