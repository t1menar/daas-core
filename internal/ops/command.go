package ops

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// commandOf собирает payload AsyncAPI для routing key job.{kind}.
// Повтор и новая задача идут в daas.jobs без expiration.
func commandOf(job Job, traceID string) (Command, error) {
	key, err := routingKey(job.Kind)
	if err != nil {
		return Command{}, err
	}
	payload, err := payloadOf(job, traceID)
	if err != nil {
		return Command{}, err
	}
	return Command{
		Exchange:   exchangeJobs,
		RoutingKey: key,
		Payload:    payload,
		JobID:      job.ID,
		ServiceID:  job.ServiceID,
		TenantID:   job.TenantID,
	}, nil
}

func routingKey(kind string) (string, error) {
	switch kind {
	case kindInit, kindUpdate, kindReanalyze, kindDiagnose, kindIndex, kindResolve:
		return "job." + kind, nil
	default:
		return "", errUnknownKind
	}
}

func payloadOf(job Job, traceID string) ([]byte, error) {
	switch job.Kind {
	case kindInit, kindReanalyze, kindDiagnose:
		return marshalPayload(simplePayload{
			JobID:     job.ID.String(),
			ServiceID: job.ServiceID.String(),
			TenantID:  job.TenantID.String(),
			Kind:      job.Kind,
			Attempt:   job.Attempt,
			TraceID:   traceID,
		})
	case kindResolve:
		return marshalPayload(resolvePayload{
			JobID:     job.ID.String(),
			ServiceID: job.ServiceID.String(),
			Kind:      job.Kind,
			Attempt:   job.Attempt,
			TraceID:   traceID,
		})
	case kindUpdate:
		head := ""
		if job.HeadSHA != nil {
			head = *job.HeadSHA
		}
		commits := job.Commits
		if commits == nil {
			commits = []string{}
		}
		return marshalPayload(updatePayload{
			JobID:               job.ID.String(),
			ServiceID:           job.ServiceID.String(),
			TenantID:            job.TenantID.String(),
			Kind:                job.Kind,
			Attempt:             job.Attempt,
			BaseSHA:             job.BaseSHA,
			HeadSHA:             head,
			CommitSHAs:          commits,
			ForceFullReanalysis: job.ForceFullReanalysis,
			TraceID:             traceID,
		})
	case kindIndex:
		if len(job.PriorPayload) > 0 {
			if raw, ok := rewriteAttempt(job.PriorPayload, job.Attempt, traceID); ok {
				return raw, nil
			}
		}
		// В строке job нет чанков. Запасной payload держит схему IndexJob.
		return marshalPayload(indexPayload{
			JobID:           job.ID.String(),
			ServiceID:       job.ServiceID.String(),
			Attempt:         job.Attempt,
			EmbeddingSource: embeddingBGE,
			FullRebuild:     false,
			Upserts:         []indexChunk{},
			Deletes:         []string{},
			TraceID:         traceID,
		})
	default:
		return nil, errUnknownKind
	}
}

func rewriteAttempt(raw []byte, attempt int, traceID string) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, false
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, false
	}
	obj["attempt"] = attempt
	obj["trace_id"] = traceID
	encoded, err := json.Marshal(obj)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func marshalPayload(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, errUnknownKind
	}
	return raw, nil
}

type simplePayload struct {
	JobID     string `json:"job_id"`
	ServiceID string `json:"service_id"`
	TenantID  string `json:"tenant_id"`
	Kind      string `json:"kind"`
	Attempt   int    `json:"attempt"`
	TraceID   string `json:"trace_id"`
}

type resolvePayload struct {
	JobID     string `json:"job_id"`
	ServiceID string `json:"service_id"`
	Kind      string `json:"kind"`
	Attempt   int    `json:"attempt"`
	TraceID   string `json:"trace_id"`
}

type updatePayload struct {
	JobID               string   `json:"job_id"`
	ServiceID           string   `json:"service_id"`
	TenantID            string   `json:"tenant_id"`
	Kind                string   `json:"kind"`
	Attempt             int      `json:"attempt"`
	BaseSHA             *string  `json:"base_sha"`
	HeadSHA             string   `json:"head_sha"`
	CommitSHAs          []string `json:"commit_shas"`
	ForceFullReanalysis bool     `json:"force_full_reanalysis"`
	TraceID             string   `json:"trace_id"`
}

type indexChunk struct {
	ChunkID     string `json:"chunk_id"`
	ContentHash string `json:"content_hash"`
}

type indexPayload struct {
	JobID           string       `json:"job_id"`
	ServiceID       string       `json:"service_id"`
	Attempt         int          `json:"attempt"`
	EmbeddingSource string       `json:"embedding_source"`
	FullRebuild     bool         `json:"full_rebuild"`
	Upserts         []indexChunk `json:"upserts"`
	Deletes         []string     `json:"deletes"`
	TraceID         string       `json:"trace_id"`
}
