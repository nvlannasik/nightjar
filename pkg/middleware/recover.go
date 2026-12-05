package middleware

import (
	"net/http"
	"runtime/debug"

	"github.com/nvlannasik/nightjar/pkg/logger"
)

// Recover turns a handler panic into a logged 500 {"error":"Internal server error"}.
// If the handler already wrote headers, no second status is written.
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			logger.FromContext(r.Context()).Error("panic in handler", "panic", rec, "stack", string(debug.Stack()))
			if sw.wrote {
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"Internal server error"}`))
		}()
		next.ServeHTTP(sw, r)
	})
}
