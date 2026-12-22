package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/users"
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
	errInvalidCreds    = &apiError{http.StatusUnauthorized, "invalid_credentials", "wrong username or password", 0}
	errUnavailable     = &apiError{http.StatusServiceUnavailable, "unavailable", "try again shortly", 0}
	errBusy            = &apiError{http.StatusServiceUnavailable, "busy", "too many requests at once; try again", 1}
	errWeakPassword    = &apiError{http.StatusUnprocessableEntity, "weak_password", "the new password must be 12 to 128 characters", 0}
	errCSRF            = &apiError{http.StatusForbidden, "csrf", "missing or wrong CSRF token", 0}
	errTooLarge        = &apiError{http.StatusRequestEntityTooLarge, "too_large", "the request body is over 16 KiB", 0}
	errUnreadBody      = &apiError{http.StatusBadRequest, "bad_request", "could not read the request body", 0}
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

var (
	errInvalidUsername = &apiError{http.StatusUnprocessableEntity, "invalid_username", "3 to 32 characters of a-z, 0-9, dot, underscore or dash, starting with a letter or digit", 0}
	errInvalidEmail    = &apiError{http.StatusUnprocessableEntity, "invalid_email", "not a plain email address", 0}
	errInvalidRole     = &apiError{http.StatusUnprocessableEntity, "invalid_role", "role must be admin, developer or read_only", 0}
	errUsernameTaken   = &apiError{http.StatusConflict, "username_taken", "that username is taken", 0}
	errEmailTaken      = &apiError{http.StatusConflict, "email_taken", "that email is in use", 0}
	errLastAdmin       = &apiError{http.StatusConflict, "last_admin", "this is the only active admin", 0}
	errUserNotFound    = &apiError{http.StatusNotFound, "not_found", "no such user", 0}
)

// validationErr maps a users.Valid* failure to its 422; nil stays nil.
func validationErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, users.ErrInvalidUsername):
		return errInvalidUsername
	case errors.Is(err, users.ErrInvalidEmail):
		return errInvalidEmail
	case errors.Is(err, users.ErrInvalidRole):
		return errInvalidRole
	case errors.Is(err, users.ErrWeakPassword):
		return errWeakPassword
	}
	return err
}
