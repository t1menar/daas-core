package httpx

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// Deps задаёт проверки readyz и дополнительные маршруты. Nil считается недоступной зависимостью.
type Deps struct {
	Postgres func(context.Context) error
	Rabbit   func(context.Context) error
	Qdrant   func(context.Context) error
	Mount    func(*http.ServeMux)
}

type healthBody struct {
	Status string `json:"status"`
}

type traceKey struct{}

// New собирает /healthz, /readyz, trace и конверт ошибок.
func New(deps Deps) http.Handler {
	deps.Postgres = orUnavailable(deps.Postgres)
	deps.Rabbit = orUnavailable(deps.Rabbit)
	deps.Qdrant = orUnavailable(deps.Qdrant)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		readyz(w, r, deps)
	})
	if deps.Mount != nil {
		deps.Mount(mux)
	}
	return Wrap(mux)
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, healthBody{Status: "ok"})
}

func readyz(w http.ResponseWriter, r *http.Request, deps Deps) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	checks := []struct {
		name    string
		message string
		probe   func(context.Context) error
	}{
		{name: "postgres", message: "Postgres недоступен", probe: deps.Postgres},
		{name: "rabbit", message: "RabbitMQ недоступен", probe: deps.Rabbit},
		{name: "qdrant", message: "Qdrant недоступен", probe: deps.Qdrant},
	}
	for _, check := range checks {
		if err := check.probe(ctx); err != nil {
			slog.Error("readyz", "dependency", check.name, "trace_id", traceFrom(ctx))
			WriteError(w, http.StatusServiceUnavailable, "NOT_READY", check.message, nil)
			return
		}
	}
	writeJSON(w, http.StatusOK, healthBody{Status: "ok"})
}

func orUnavailable(probe func(context.Context) error) func(context.Context) error {
	if probe != nil {
		return probe
	}
	return func(context.Context) error {
		return errors.New("не задана")
	}
}

func withTrace(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := newTraceID()
		if err != nil {
			slog.Error("trace")
			WriteError(w, http.StatusInternalServerError, "INTERNAL", "Внутренняя ошибка", nil)
			return
		}
		w.Header().Set("X-Trace-Id", id)
		ctx := context.WithValue(r.Context(), traceKey{}, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func traceFrom(ctx context.Context) string {
	return TraceID(ctx)
}

// TraceID возвращает X-Trace-Id запроса или пустую строку.
func TraceID(ctx context.Context) string {
	id, _ := ctx.Value(traceKey{}).(string)
	return id
}

func newTraceID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16]), nil
}
