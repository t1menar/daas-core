package httpx

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// Error это доменная ошибка с устойчивым кодом. Текст видит человек.
type Error struct {
	Code    string
	Message string
	Details map[string]any
}

// Error возвращает код, а не текст для человека.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Code
}

type errorBody struct {
	Error errorPayload `json:"error"`
}

type errorPayload struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

// WriteError пишет тело ошибки и не подставляет текст драйвера.
func WriteError(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	writeJSON(w, status, errorBody{Error: errorPayload{
		Code:    code,
		Message: message,
		Details: details,
	}})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Error("json", "err", err.Error())
	}
}
