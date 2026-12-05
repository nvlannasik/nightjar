package middleware

import (
	"net/http"
	"time"

	"github.com/nvlannasik/nightjar/pkg/logger"
)

// statusWriter records the status; Unwrap keeps http.ResponseController (flush) working.
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusWriter) WriteHeader(code int) {
	if !s.wrote {
		s.status, s.wrote = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	s.wrote = true
	return s.ResponseWriter.Write(b)
}

// Flush makes streaming (SSE) work through the wrapper; a flush commits the header.
func (s *statusWriter) Flush() {
	s.wrote = true
	_ = http.NewResponseController(s.ResponseWriter).Flush()
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Logging writes one debug-level "http" line (TS logs it at its http level, dropped in prod) per request: method, path, status, durationMs.
func Logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			logger.FromContext(r.Context()).Debug("http",
				"method", r.Method, "path", r.URL.Path, "status", sw.status,
				"durationMs", time.Since(start).Milliseconds())
		}()
		next.ServeHTTP(sw, r)
	})
}
