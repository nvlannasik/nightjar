// Package api is the dashboard's REST API: handlers behind the generated strict server (api/openapi.yaml).
package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/pkg/passhash"
)

// Deps is what the handlers need; the real stores satisfy the interfaces, tests pass fakes.
type Deps struct {
	Users    UserStore
	Sessions SessionStore
	Throttle Throttle
	Now      func() time.Time
	Log      *slog.Logger
	// Verify and Hash default to passhash's; tests wrap them to count calls or answer ErrBusy.
	Verify func(password, encoded string) (bool, error)
	Hash   func(password string) (string, error)
}

// Server serves /api/v1.
type Server struct {
	d Deps
	// inflight holds usernames with a sign-in or password check between Wait and Fail/Succeed. In-process
	// only, which is right while the agent runs a single replica.
	inflight sync.Map
	dummy    string // a real hash no password matches, verified for unknown users so they cost the same time
}

// New fills Deps' defaults (the clock, the logger). It fails when the dummy hash cannot be made: sign-in
// of unknown users would then differ in timing, so the server must not start.
func New(d Deps) (*Server, error) {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Verify == nil {
		d.Verify = passhash.Verify
	}
	if d.Hash == nil {
		d.Hash = passhash.Hash
	}
	s := &Server{d: d}
	var err error
	if s.dummy, err = d.Hash("nightjar dummy password"); err != nil {
		return nil, fmt.Errorf("api: cannot make the dummy password hash: %w", err)
	}
	return s, nil
}

// Handler serves /api/v1: recover, the 10 s budget, 404/405, the session and CSRF gate (all around the
// whole generated handler, so an anonymous request is 401 before any body or path parameter is read), then
// the generated router, whose strict middleware applies the role check.
func (s *Server) Handler() http.Handler {
	strict := gen.NewStrictHandlerWithOptions(&handlers{Server: s}, []gen.StrictMiddlewareFunc{roleMiddleware},
		gen.StrictHTTPServerOptions{RequestErrorHandlerFunc: writeBadRequest, ResponseErrorHandlerFunc: writeAPIError})
	h := gen.HandlerWithOptions(strict, gen.StdHTTPServerOptions{BaseURL: "/api/v1", ErrorHandlerFunc: writeBadRequest})
	return s.recoverer(s.gate(h))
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

// handlers is the generated StrictServerInterface: the auth operations are real, the user-management ones
// answer 501 until Task 4.
type handlers struct {
	*Server
	unimplemented
}

// unimplemented answers 501 for every operation Task 4 has yet to build.
type unimplemented struct{}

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
