// Package ops выполняет команды админки, DLQ и reaper.
package ops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"

	"github.com/google/uuid"
)

// DLQRow это строка, которую приёмник пишет в одной транзакции с consumer_inbox.
type DLQRow struct {
	MessageID    string
	QueueName    string
	RoutingKey   string
	Payload      []byte
	ErrorMessage string
	Attempts     int
	JobID        *uuid.UUID
}

// DLQRepo сохраняет строку DLQ. false значит, что message_id уже был.
type DLQRepo interface {
	Save(ctx context.Context, row DLQRow) (bool, error)
}

// IngestResult это итог одной доставки в q.dlq.
type IngestResult struct {
	Created   bool
	MessageID string
}

// Service принимает payload q.dlq и считает ключ идемпотентности.
type Service struct {
	repo DLQRepo
}

// NewService собирает приёмник DLQ поверх хранилища.
func NewService(repo DLQRepo) *Service {
	return &Service{repo: repo}
}

// Ingest пишет dlq_message один раз. Повтор того же канонического payload возвращает тот же sha256.
func (s *Service) Ingest(ctx context.Context, body []byte) (IngestResult, error) {
	canon, err := CanonicalJSON(body)
	if err != nil {
		return IngestResult{}, permanentError{msg: "полезная нагрузка DLQ не разобрана"}
	}
	sum := sha256.Sum256(canon)
	messageID := hex.EncodeToString(sum[:])
	row, err := mapEnvelope(body)
	if err != nil {
		return IngestResult{}, permanentError{msg: err.Error()}
	}
	row.MessageID = messageID
	row.QueueName = "q.dlq"
	row.Payload = append([]byte(nil), body...)
	created, err := s.repo.Save(ctx, row)
	if err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Created: created, MessageID: messageID}, nil
}

// IsPermanent отличает битый payload от сбоя записи. Битый payload в очередь не возвращают.
func IsPermanent(err error) bool {
	var target permanentError
	return errors.As(err, &target)
}

type permanentError struct {
	msg string
}

func (e permanentError) Error() string { return e.msg }

// CanonicalJSON сортирует ключи объектов на всех уровнях и убирает пробелы.
func CanonicalJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("лишние данные")
		}
		return nil, err
	}
	return encodeValue(value)
}

func mapEnvelope(body []byte) (DLQRow, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return DLQRow{}, errors.New("полезная нагрузка DLQ не разобрана")
	}
	for _, key := range []string{"origin_routing_key", "attempt", "error_message", "message"} {
		if len(raw[key]) == 0 {
			return DLQRow{}, errors.New("полезная нагрузка DLQ не разобрана")
		}
	}
	var routingKey string
	if err := json.Unmarshal(raw["origin_routing_key"], &routingKey); err != nil || !allowedRoutingKey(routingKey) {
		return DLQRow{}, errors.New("полезная нагрузка DLQ не разобрана")
	}
	var attempt int
	if err := json.Unmarshal(raw["attempt"], &attempt); err != nil {
		return DLQRow{}, errors.New("полезная нагрузка DLQ не разобрана")
	}
	var errorMessage string
	if err := json.Unmarshal(raw["error_message"], &errorMessage); err != nil {
		return DLQRow{}, errors.New("полезная нагрузка DLQ не разобрана")
	}
	var message map[string]json.RawMessage
	if err := json.Unmarshal(raw["message"], &message); err != nil || message == nil {
		return DLQRow{}, errors.New("полезная нагрузка DLQ не разобрана")
	}
	row := DLQRow{RoutingKey: routingKey, ErrorMessage: errorMessage, Attempts: attempt}
	if rawID, ok := message["job_id"]; ok && len(rawID) > 0 && string(rawID) != "null" {
		var text string
		if err := json.Unmarshal(rawID, &text); err != nil {
			return DLQRow{}, errors.New("полезная нагрузка DLQ не разобрана")
		}
		id, err := uuid.Parse(text)
		if err != nil {
			return DLQRow{}, errors.New("полезная нагрузка DLQ не разобрана")
		}
		row.JobID = &id
	}
	return row, nil
}

func allowedRoutingKey(key string) bool {
	switch key {
	case "job.init", "job.update", "job.reanalyze", "job.diagnose", "job.index", "job.resolve":
		return true
	default:
		return false
	}
}

func encodeValue(value any) ([]byte, error) {
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		var buf bytes.Buffer
		buf.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			encodedKey, err := encodeString(key)
			if err != nil {
				return nil, err
			}
			buf.Write(encodedKey)
			buf.WriteByte(':')
			encoded, err := encodeValue(typed[key])
			if err != nil {
				return nil, err
			}
			buf.Write(encoded)
		}
		buf.WriteByte('}')
		return buf.Bytes(), nil
	case []any:
		var buf bytes.Buffer
		buf.WriteByte('[')
		for i, item := range typed {
			if i > 0 {
				buf.WriteByte(',')
			}
			encoded, err := encodeValue(item)
			if err != nil {
				return nil, err
			}
			buf.Write(encoded)
		}
		buf.WriteByte(']')
		return buf.Bytes(), nil
	case json.Number:
		return []byte(typed.String()), nil
	case string:
		return encodeString(typed)
	case bool:
		if typed {
			return []byte("true"), nil
		}
		return []byte("false"), nil
	case nil:
		return []byte("null"), nil
	default:
		return nil, errors.New("полезная нагрузка DLQ не разобрана")
	}
}

func encodeString(value string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
