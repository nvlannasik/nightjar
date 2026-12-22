package api

import (
	"context"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/users"
)

// UserStore is the method set of *users.Store; tests pass fakes.
type UserStore interface {
	Count(ctx context.Context) (int, error)
	ActiveAdmins(ctx context.Context) (int, error)
	Create(ctx context.Context, nu users.NewUser) (users.User, error)
	ByUsername(ctx context.Context, name string) (users.User, bool, error)
	ByID(ctx context.Context, id int64) (users.User, bool, error)
	List(ctx context.Context) ([]users.User, error)
	Update(ctx context.Context, id int64, p users.Patch) (users.User, error)
	SetPassword(ctx context.Context, id int64, hash string) error
	SetPasswordAndRevoke(ctx context.Context, id int64, hash, keepToken string) error
	TouchLogin(ctx context.Context, id int64) error
}

// IncidentReader is the method set of *incidents.Store the dashboard reads (Task 2 extends it).
type IncidentReader interface {
	List(ctx context.Context, f incidents.Filter) (incidents.Page, error)
	CountOpen(ctx context.Context) (n int, capped bool, err error)
}

// SessionStore is the method set of *users.Sessions.
type SessionStore interface {
	Create(ctx context.Context, userID int64, ua, ip string, now time.Time) (token, csrf string, err error)
	Lookup(ctx context.Context, token string, now time.Time) (users.Session, users.User, bool, error)
	Delete(ctx context.Context, token string) error
	DeleteForUser(ctx context.Context, userID int64) error
	Prune(ctx context.Context, now time.Time) (int64, error)
}

// Throttle is *users.Throttle without ClearUser, which only the users command needs.
type Throttle interface {
	Wait(ctx context.Context, username, ip string, now time.Time) (time.Duration, error)
	Fail(ctx context.Context, username, ip string, now time.Time) error
	Succeed(ctx context.Context, username, ip string) error
	Prune(ctx context.Context, olderThan time.Time) (int64, error)
}

var (
	_ UserStore      = (*users.Store)(nil)
	_ IncidentReader = (*incidents.Store)(nil)
	_ SessionStore   = (*users.Sessions)(nil)
	_ Throttle       = (*users.Throttle)(nil)
)
