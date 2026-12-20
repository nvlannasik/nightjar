package users

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxBackoff = 60 * time.Second
	ipWindow   = 10 * time.Minute
	ipMax      = 20
)

// Throttle delays sign-in attempts; it never locks an account. Per username: consecutive failures
// back off 1 s, 2 s, 4 s … up to 60 s. Per address: at most 20 failed attempts per 10 minutes
// (successful sign-ins are not counted).
type Throttle struct{ pool *pgxpool.Pool }

// NewThrottle wraps pool.
func NewThrottle(pool *pgxpool.Pool) *Throttle { return &Throttle{pool: pool} }

func (t *Throttle) row(ctx context.Context, key string) (n int, last time.Time, ok bool, err error) {
	err = t.pool.QueryRow(ctx, `SELECT failures, last_failure_at FROM login_throttle WHERE key = $1`, key).Scan(&n, &last)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, false, nil
	}
	return n, last, err == nil, err
}

// Wait is how long the caller must wait before an attempt is allowed; 0 means now. An empty ip skips
// the per-address check.
func (t *Throttle) Wait(ctx context.Context, username, ip string, now time.Time) (time.Duration, error) {
	var wait time.Duration
	if n, last, ok, err := t.row(ctx, "u:"+username); err != nil {
		return 0, err
	} else if ok && n > 0 {
		backoff := maxBackoff
		if n <= 6 { // 1<<5 s = 32 s; past that the cap applies, and the shift stays small
			backoff = time.Second << (n - 1)
		}
		wait = backoff - now.Sub(last)
	}
	if ip != "" {
		if n, last, ok, err := t.row(ctx, "ip:"+ip); err != nil {
			return 0, err
		} else if ok && n >= ipMax {
			wait = max(wait, ipWindow-now.Sub(last))
		}
	}
	return max(wait, 0), nil
}

// Fail records a failed attempt for the username and, when ip is not empty, the address. The
// address count restarts once its last failure is older than the window.
func (t *Throttle) Fail(ctx context.Context, username, ip string, now time.Time) error {
	if _, err := t.pool.Exec(ctx,
		`INSERT INTO login_throttle (key, failures, last_failure_at) VALUES ($1, 1, $2)
     ON CONFLICT (key) DO UPDATE SET failures = login_throttle.failures + 1, last_failure_at = $2`,
		"u:"+username, now); err != nil {
		return err
	}
	if ip == "" {
		return nil
	}
	_, err := t.pool.Exec(ctx,
		`INSERT INTO login_throttle (key, failures, last_failure_at) VALUES ($1, 1, $2)
     ON CONFLICT (key) DO UPDATE SET
       failures = CASE WHEN $2 - login_throttle.last_failure_at > $3 * interval '1 second' THEN 1 ELSE login_throttle.failures + 1 END,
       last_failure_at = $2`,
		"ip:"+ip, now, ipWindow.Seconds())
	return err
}

// Succeed clears the username's failures; the address's count stays.
func (t *Throttle) Succeed(ctx context.Context, username string) error {
	_, err := t.pool.Exec(ctx, `DELETE FROM login_throttle WHERE key = $1`, "u:"+username)
	return err
}
