package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"
)

// Error это доменная ошибка с устойчивым кодом. Текст видит человек.
type Error struct {
	Code    string
	Message string
	Details map[string]any
	Status  int
}

// Error возвращает код, а не текст для человека.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Code
}

// HTTPStatus возвращает статус контракта. Ноль в Status значит статус кода.
func (e *Error) HTTPStatus() int {
	if e == nil {
		return http.StatusInternalServerError
	}
	if e.Status != 0 {
		return e.Status
	}
	return HTTPStatus(e.Code)
}

type codeSpec struct {
	status  int
	message string
}

var catalog = map[string]codeSpec{
	"VALIDATION_ERROR":     {http.StatusBadRequest, "Некорректный запрос"},
	"TENANT_NOT_FOUND":     {http.StatusNotFound, "Тенант не найден"},
	"SERVICE_NOT_FOUND":    {http.StatusNotFound, "Сервис не найден"},
	"SECTION_NOT_FOUND":    {http.StatusNotFound, "Раздел не найден"},
	"JOB_NOT_FOUND":        {http.StatusNotFound, "Задача не найдена"},
	"STUB_NOT_FOUND":       {http.StatusNotFound, "Заглушка не найдена"},
	"DLQ_NOT_FOUND":        {http.StatusNotFound, "Запись DLQ не найдена"},
	"CONFLICT":             {http.StatusConflict, "Конфликт"},
	"EVENT_ID_EXPIRED":     {http.StatusConflict, "Событие уже удалено, нужен полный refetch"},
	"SERVICE_NOT_READY":    {http.StatusConflict, "Целевая ветка ещё не определена"},
	"BRANCH_MISMATCH":      {http.StatusConflict, "Коммит не в целевой ветке"},
	"JOB_NOT_RETRYABLE":    {http.StatusConflict, "Повторить можно только failed job"},
	"JOB_NOT_CANCELLABLE":  {http.StatusConflict, "Отменить можно только batching или queued"},
	"DIFF_TOO_LARGE":       {http.StatusRequestEntityTooLarge, "Сжатый diff больше предела"},
	"NOT_READY":            {http.StatusServiceUnavailable, "Сервис не готов"},
	"TOKEN_DECRYPT_FAILED": {http.StatusInternalServerError, "Токен не расшифрован"},
	"INTERNAL":             {http.StatusInternalServerError, "Внутренняя ошибка"},
}

// HTTPStatus возвращает статус кода из контракта. Неизвестный код даёт 500.
func HTTPStatus(code string) int {
	if spec, ok := catalog[code]; ok {
		return spec.status
	}
	return http.StatusInternalServerError
}

// NewError собирает доменную ошибку. Пустой текст заменяется фразой контракта.
func NewError(code, message string, details map[string]any) *Error {
	return &Error{Code: code, Message: message, Details: details, Status: HTTPStatus(code)}
}

type errorBody struct {
	Error errorPayload `json:"error"`
}

type errorPayload struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

// WriteDomain пишет доменную ошибку. Неизвестный тип становится INTERNAL.
func WriteDomain(w http.ResponseWriter, err error) {
	var domain *Error
	if !errors.As(err, &domain) || domain == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL", "", nil)
		return
	}
	WriteError(w, domain.HTTPStatus(), domain.Code, domain.Message, domain.Details)
}

// WriteError пишет JSON-конверт. Текст драйвера, секрет и стек в ответ не попадают.
// Нулевой status берётся из кода контракта.
func WriteError(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	status, body := encodeEnvelope(status, code, message, details)
	writeBytes(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		writeBytes(w, http.StatusInternalServerError, []byte("{\"error\":{\"code\":\"INTERNAL\",\"message\":\"Внутренняя ошибка\",\"details\":{}}}\n"))
		return
	}
	writeBytes(w, status, append(raw, '\n'))
}

func writeBytes(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		slog.Error("json", "err", err.Error())
	}
}

func encodeEnvelope(status int, code, message string, details map[string]any) (int, []byte) {
	status, code, message, details = normalize(status, code, message, details)
	raw, err := json.Marshal(errorBody{Error: errorPayload{
		Code:    code,
		Message: message,
		Details: details,
	}})
	if err != nil {
		return http.StatusInternalServerError, []byte("{\"error\":{\"code\":\"INTERNAL\",\"message\":\"Внутренняя ошибка\",\"details\":{}}}\n")
	}
	return status, append(raw, '\n')
}

func normalize(status int, code, message string, details map[string]any) (int, string, string, map[string]any) {
	spec, known := catalog[code]
	if !known || code == "INTERNAL" {
		if status < http.StatusInternalServerError {
			status = http.StatusInternalServerError
		}
		return status, "INTERNAL", catalog["INTERNAL"].message, map[string]any{}
	}
	if status == 0 {
		status = spec.status
	}
	message = safeMessage(message, spec.message)
	return status, code, message, sanitizeDetails(details)
}

func safeMessage(message, fallback string) string {
	message = strings.TrimSpace(message)
	if message == "" || sensitiveText(message) || !hasCyrillic(message) {
		return fallback
	}
	return message
}

func hasCyrillic(s string) bool {
	for _, r := range s {
		if (r >= 'А' && r <= 'я') || r == 'ё' || r == 'Ё' {
			return true
		}
	}
	return false
}

func sanitizeDetails(in map[string]any) map[string]any {
	if len(in) == 0 {
		return map[string]any{}
	}
	out := map[string]any{}
	for key, value := range in {
		if sensitiveKey(key) {
			continue
		}
		clean, ok := sanitizeValue(key, value, 0)
		if !ok {
			continue
		}
		out[key] = clean
	}
	return out
}

func sanitizeValue(key string, value any, depth int) (any, bool) {
	if depth > 4 || value == nil {
		return nil, false
	}
	switch v := value.(type) {
	case string:
		if key == "field" && !safeFieldName(v) {
			return nil, false
		}
		if sensitiveText(v) || utf8.RuneCountInString(v) > 200 {
			return nil, false
		}
		return v, true
	case bool:
		return v, true
	case json.Number:
		if _, err := v.Int64(); err != nil {
			f, ferr := v.Float64()
			if ferr != nil {
				return nil, false
			}
			return f, true
		}
		i, err := v.Int64()
		if err != nil {
			return nil, false
		}
		return i, true
	case float64:
		return v, true
	case int:
		return v, true
	case int64:
		return v, true
	case map[string]any:
		nested := sanitizeDetails(v)
		return nested, true
	case []any:
		items := make([]any, 0, len(v))
		for _, item := range v {
			clean, ok := sanitizeValue("", item, depth+1)
			if ok {
				items = append(items, clean)
			}
		}
		return items, true
	default:
		return nil, false
	}
}

func sensitiveKey(key string) bool {
	switch strings.ToLower(key) {
	case "stack", "stacktrace", "stack_trace", "trace", "password", "passwd", "secret",
		"token", "ciphertext", "dsn", "authorization", "cookie", "api_key", "apikey",
		"key", "database_url", "err", "error", "panic":
		return true
	default:
		return false
	}
}

func sensitiveText(s string) bool {
	if strings.ContainsAny(s, "\n\r") {
		return true
	}
	low := strings.ToLower(s)
	markers := []string{
		"://", "bearer ", "password", "secret", "ciphertext", "goroutine",
		".go:", "runtime/", "stack trace", "api_key", "authorization:",
	}
	for _, marker := range markers {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func safeFieldName(name string) bool {
	if name == "" || utf8.RuneCountInString(name) > 64 {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_':
		case i > 0 && (r >= '0' && r <= '9' || r == '.' || r == '-'):
		default:
			return false
		}
	}
	return true
}

func fallback(status int) (int, string, string) {
	switch status {
	case http.StatusBadRequest:
		return status, "VALIDATION_ERROR", catalog["VALIDATION_ERROR"].message
	case http.StatusNotFound:
		return status, "SERVICE_NOT_FOUND", "Ресурс не найден"
	case http.StatusMethodNotAllowed:
		return status, "VALIDATION_ERROR", "Метод не поддерживается"
	case http.StatusRequestEntityTooLarge:
		return status, "DIFF_TOO_LARGE", catalog["DIFF_TOO_LARGE"].message
	case http.StatusUnprocessableEntity:
		return status, "VALIDATION_ERROR", catalog["VALIDATION_ERROR"].message
	case http.StatusConflict:
		return status, "CONFLICT", catalog["CONFLICT"].message
	case http.StatusServiceUnavailable:
		return status, "NOT_READY", catalog["NOT_READY"].message
	default:
		if status >= http.StatusInternalServerError {
			return status, "INTERNAL", catalog["INTERNAL"].message
		}
		if status >= http.StatusBadRequest {
			return status, "VALIDATION_ERROR", catalog["VALIDATION_ERROR"].message
		}
		return http.StatusInternalServerError, "INTERNAL", catalog["INTERNAL"].message
	}
}

type parsedEnvelope struct {
	code    string
	message string
	details map[string]any
}

func parseEnvelope(body []byte) (parsedEnvelope, bool) {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(body)))
	dec.UseNumber()
	var top map[string]json.RawMessage
	if err := dec.Decode(&top); err != nil || dec.More() || len(top) != 1 {
		return parsedEnvelope{}, false
	}
	raw, ok := top["error"]
	if !ok {
		return parsedEnvelope{}, false
	}
	var payload struct {
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Details json.RawMessage `json:"details"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return parsedEnvelope{}, false
	}
	if _, known := catalog[payload.Code]; !known || strings.TrimSpace(payload.Message) == "" {
		return parsedEnvelope{}, false
	}
	if len(payload.Details) == 0 || payload.Details[0] != '{' {
		return parsedEnvelope{}, false
	}
	detailsDec := json.NewDecoder(bytes.NewReader(payload.Details))
	detailsDec.UseNumber()
	var details map[string]any
	if err := detailsDec.Decode(&details); err != nil {
		return parsedEnvelope{}, false
	}
	return parsedEnvelope{code: payload.Code, message: payload.Message, details: details}, true
}

func present(status int, body []byte) (int, []byte) {
	if env, ok := parseEnvelope(body); ok {
		return encodeEnvelope(status, env.code, env.message, env.details)
	}
	status, code, message := fallback(status)
	return encodeEnvelope(status, code, message, nil)
}
