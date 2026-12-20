package api

import (
	"errors"
	"net/http"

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
	status    int
	code, msg string
}

func (e *apiError) Error() string { return e.code + ": " + e.msg }

var (
	errUnauthenticated = &apiError{http.StatusUnauthorized, "unauthenticated", "sign in first"}
	errForbidden       = &apiError{http.StatusForbidden, "forbidden", "your role cannot do this"}
	errNotImplemented  = &apiError{http.StatusNotImplemented, "not_implemented", "not implemented yet"}
)

func writeAPIError(w http.ResponseWriter, _ *http.Request, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		writeError(w, ae.status, ae.code, ae.msg)
		return
	}
	writeError(w, http.StatusInternalServerError, "internal", "internal error")
}

func writeBadRequest(w http.ResponseWriter, _ *http.Request, err error) {
	writeError(w, http.StatusBadRequest, "bad_request", err.Error())
}
