package httpx

import (
	"bytes"
	"log/slog"
	"net/http"
)

// Wrap ставит X-Trace-Id, ловит панику и переводит любой ошибочный статус в JSON-конверт.
func Wrap(next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	return withTrace(guard(next))
}

type capture struct {
	http.ResponseWriter
	status    int
	buf       bytes.Buffer
	forwarded bool
	done      bool
}

func (c *capture) WriteHeader(code int) {
	if c.status != 0 {
		return
	}
	c.status = code
	if code < http.StatusBadRequest {
		c.ResponseWriter.WriteHeader(code)
		c.forwarded = true
	}
}

func (c *capture) Write(p []byte) (int, error) {
	if c.done {
		return len(p), nil
	}
	if c.status == 0 {
		c.WriteHeader(http.StatusOK)
	}
	if c.forwarded {
		return c.ResponseWriter.Write(p)
	}
	return c.buf.Write(p)
}

func (c *capture) Unwrap() http.ResponseWriter {
	return c.ResponseWriter
}

func (c *capture) Flush() {
	if !c.forwarded {
		return
	}
	if flusher, ok := c.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (c *capture) finish(r *http.Request) {
	if c.done || c.forwarded || c.status == 0 {
		return
	}
	status, body := present(c.status, c.buf.Bytes())
	if envelopeCode(body) == "INTERNAL" {
		slog.Error("внутренняя ошибка", "trace_id", traceFrom(r.Context()))
	}
	c.writeRaw(status, body)
}

func (c *capture) writeFallback(r *http.Request, status int) {
	if c.done || c.forwarded {
		return
	}
	outStatus, body := present(status, nil)
	slog.Error("panic", "trace_id", traceFrom(r.Context()))
	c.writeRaw(outStatus, body)
}

func (c *capture) writeRaw(status int, body []byte) {
	c.ResponseWriter.Header().Set("Content-Type", "application/json")
	c.ResponseWriter.Header().Del("Content-Length")
	c.ResponseWriter.WriteHeader(status)
	if _, err := c.ResponseWriter.Write(body); err != nil {
		slog.Error("json", "err", err.Error())
	}
	c.done = true
}

func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cw := &capture{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				cw.writeFallback(r, http.StatusInternalServerError)
			}
			cw.finish(r)
		}()
		if err := validateRequest(r); err != nil {
			WriteDomain(cw, err)
			return
		}
		next.ServeHTTP(cw, r)
	})
}

func envelopeCode(body []byte) string {
	env, ok := parseEnvelope(body)
	if !ok {
		return ""
	}
	return env.code
}
