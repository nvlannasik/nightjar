package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/logger"
)

// BearerAuth requires "Authorization: Bearer <token>". Both sides are hashed first,
// so the comparison is constant-time and the token length never leaks.
func BearerAuth(token string) func(http.Handler) http.Handler {
	want := sha256.Sum256([]byte(token))
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			provided, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			got := sha256.Sum256([]byte(provided))
			if !found || provided == "" || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				logger.FromContext(r.Context()).Warn("Rejected unauthenticated request", "path", r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
