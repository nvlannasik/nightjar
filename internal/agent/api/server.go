// Package api is the dashboard's REST API: handlers behind the generated strict server (api/openapi.yaml).
package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
)

// Deps is what the handlers need; the real stores satisfy the interfaces, tests pass fakes.
type Deps struct {
	Users    UserStore
	Sessions SessionStore
	Throttle Throttle
	Now      func() time.Time
	Log      *slog.Logger
}

// Server serves /api/v1.
type Server struct{ d Deps }

// New fills Deps' defaults (the clock, the logger).
func New(d Deps) *Server {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	return &Server{d: d}
}

// Handler serves the generated routes under /api/v1 behind recover. Session and CSRF are pass-through
// hooks until Task 3; the role check is a strict middleware because that is where the operationId is known.
func (s *Server) Handler() http.Handler {
	strict := gen.NewStrictHandlerWithOptions(unimplemented{}, []gen.StrictMiddlewareFunc{roleMiddleware},
		gen.StrictHTTPServerOptions{RequestErrorHandlerFunc: writeBadRequest, ResponseErrorHandlerFunc: writeAPIError})
	h := gen.HandlerWithOptions(strict, gen.StdHTTPServerOptions{BaseURL: "/api/v1", ErrorHandlerFunc: writeBadRequest})
	return s.recoverer(h)
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.d.Log.ErrorContext(r.Context(), "api panic", "panic", v)
				writeError(w, http.StatusInternalServerError, "internal", "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// unimplemented answers 501 for every operation until Tasks 3-4 give them handlers.
type unimplemented struct{}

func (unimplemented) Login(context.Context, gen.LoginRequestObject) (gen.LoginResponseObject, error) {
	return nil, errNotImplemented
}
func (unimplemented) Logout(context.Context, gen.LogoutRequestObject) (gen.LogoutResponseObject, error) {
	return nil, errNotImplemented
}
func (unimplemented) Me(context.Context, gen.MeRequestObject) (gen.MeResponseObject, error) {
	return nil, errNotImplemented
}
func (unimplemented) ChangeOwnPassword(context.Context, gen.ChangeOwnPasswordRequestObject) (gen.ChangeOwnPasswordResponseObject, error) {
	return nil, errNotImplemented
}
func (unimplemented) ListUsers(context.Context, gen.ListUsersRequestObject) (gen.ListUsersResponseObject, error) {
	return nil, errNotImplemented
}
func (unimplemented) CreateUser(context.Context, gen.CreateUserRequestObject) (gen.CreateUserResponseObject, error) {
	return nil, errNotImplemented
}
func (unimplemented) GetUser(context.Context, gen.GetUserRequestObject) (gen.GetUserResponseObject, error) {
	return nil, errNotImplemented
}
func (unimplemented) UpdateUser(context.Context, gen.UpdateUserRequestObject) (gen.UpdateUserResponseObject, error) {
	return nil, errNotImplemented
}
func (unimplemented) SetUserPassword(context.Context, gen.SetUserPasswordRequestObject) (gen.SetUserPasswordResponseObject, error) {
	return nil, errNotImplemented
}
func (unimplemented) RevokeUserSessions(context.Context, gen.RevokeUserSessionsRequestObject) (gen.RevokeUserSessionsResponseObject, error) {
	return nil, errNotImplemented
}
