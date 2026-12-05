// Package middleware holds the HTTP handlers wrapped around every Nightjar server.
package middleware

import (
	"net/http"
	"uuid"

	"github.com/nvlannasik/nightjar/pkg/logger"
)

// RequestID gives each request a fresh UUID, carried as the logger's correlationId.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(logger.WithCorrelationID(r.Context(), uuid.NewV4().String())))
	})
}
