package ops_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/t1menar/daas-core/internal/ops"
)

func TestIngestMapsEnvelopeAndRepeatsSameSHA(t *testing.T) {
	jobID := uuid.MustParse("11111111-1111-4111-8111-111111111111")
	body := []byte(`{"message":{"job_id":"11111111-1111-4111-8111-111111111111","attempt":1},"error_message":"сбой индекса","attempt":5,"origin_routing_key":"job.index"}`)
	repo := &scriptRepo{}
	svc := ops.NewService(repo)
	ctx := context.Background()
	first, err := svc.Ingest(ctx, body)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Created {
		t.Fatal("первая запись не создана")
	}
	wantSHA := sha256.Sum256([]byte(`{"attempt":5,"error_message":"сбой индекса","message":{"attempt":1,"job_id":"11111111-1111-4111-8111-111111111111"},"origin_routing_key":"job.index"}`))
	wantID := hex.EncodeToString(wantSHA[:])
	if first.MessageID != wantID {
		t.Fatalf("sha %s", first.MessageID)
	}
	if len(repo.rows) != 1 {
		t.Fatalf("строк %d", len(repo.rows))
	}
	row := repo.rows[0]
	if row.QueueName != "q.dlq" || row.RoutingKey != "job.index" || row.ErrorMessage != "сбой индекса" || row.Attempts != 5 {
		t.Fatalf("строка %+v", row)
	}
	if row.JobID == nil || *row.JobID != jobID {
		t.Fatalf("job %v", row.JobID)
	}
	spaced := []byte(" { \"origin_routing_key\" : \"job.index\" , \"attempt\" : 5 , \"error_message\" : \"сбой индекса\" , \"message\" : { \"attempt\" : 1 , \"job_id\" : \"11111111-1111-4111-8111-111111111111\" } } ")
	second, err := svc.Ingest(ctx, spaced)
	if err != nil {
		t.Fatal(err)
	}
	if second.Created || second.MessageID != wantID {
		t.Fatalf("повтор %+v", second)
	}
	if len(repo.rows) != 1 {
		t.Fatalf("после повтора строк %d", len(repo.rows))
	}
}

func TestIngestRejectsBadPayload(t *testing.T) {
	svc := ops.NewService(&scriptRepo{})
	ctx := context.Background()
	for _, body := range []string{
		`{`,
		`{"attempt":5,"error_message":"сбой","message":{}}`,
		`{"origin_routing_key":"job.retry","attempt":5,"error_message":"сбой","message":{}}`,
		`{"origin_routing_key":"job.index","attempt":5,"error_message":"сбой","message":"нет"}`,
		`{"origin_routing_key":"job.index","attempt":5,"error_message":"сбой","message":{"job_id":"не-uuid"}}`,
	} {
		_, err := svc.Ingest(ctx, []byte(body))
		if !ops.IsPermanent(err) {
			t.Fatalf("тело %s ошибка %v", body, err)
		}
	}
}

func TestIngestStoreErrorIsTransient(t *testing.T) {
	repo := &scriptRepo{err: errors.New("postgres")}
	_, err := ops.NewService(repo).Ingest(context.Background(), []byte(`{"origin_routing_key":"job.index","attempt":1,"error_message":"сбой","message":{}}`))
	if err == nil || ops.IsPermanent(err) {
		t.Fatalf("ошибка %v", err)
	}
	if len(repo.rows) != 0 {
		t.Fatal("сбой записи оставил строку в подделке")
	}
}

type scriptRepo struct {
	rows []ops.DLQRow
	err  error
}

func (r *scriptRepo) Save(_ context.Context, row ops.DLQRow) (bool, error) {
	if r.err != nil {
		return false, r.err
	}
	for _, existing := range r.rows {
		if existing.MessageID == row.MessageID {
			return false, nil
		}
	}
	r.rows = append(r.rows, row)
	return true, nil
}
