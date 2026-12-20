package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// writeError writes the contract's Error shape.
func writeError(w http.ResponseWriter, status int, code, msg string) {
	body, err := response.Marshal(gen.Error{Error: struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{Code: code, Message: msg}})
	if err != nil {
		http.Error(w, msg, status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// apiError is an error a handler or middleware returns for the response error hook to write.
type apiError struct {
	status     int
	code, msg  string
	retryAfter int // seconds; 0 sends no Retry-After header
}

func (e *apiError) Error() string { return e.code + ": " + e.msg }

var (
	errUnauthenticated = &apiError{http.StatusUnauthorized, "unauthenticated", "sign in first", 0}
	errForbidden       = &apiError{http.StatusForbidden, "forbidden", "your role cannot do this", 0}
	errNotImplemented  = &apiError{http.StatusNotImplemented, "not_implemented", "not implemented yet", 0}
	errInvalidCreds    = &apiError{http.StatusUnauthorized, "invalid_credentials", "wrong username or password", 0}
	errUnavailable     = &apiError{http.StatusServiceUnavailable, "unavailable", "try again shortly", 0}
	errBusy            = &apiError{http.StatusServiceUnavailable, "busy", "too many sign-ins at once; try again", 1}
	errWeakPassword    = &apiError{http.StatusUnprocessableEntity, "weak_password", "the new password must be 12 to 128 characters", 0}
	errCSRF            = &apiError{http.StatusForbidden, "csrf", "missing or wrong CSRF token", 0}
	errInternal        = &apiError{http.StatusInternalServerError, "internal", "internal error", 0}
)

func writeAPIError(w http.ResponseWriter, _ *http.Request, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		if ae.retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(ae.retryAfter))
		}
		writeError(w, ae.status, ae.code, ae.msg)
		return
	}
	writeError(w, http.StatusInternalServerError, "internal", "internal error")
}

func writeBadRequest(w http.ResponseWriter, _ *http.Request, err error) {
	writeError(w, http.StatusBadRequest, "bad_request", err.Error())
}
