package users

import (
	"context"
	"errors"
	"net/netip"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxBackoff = 60 * time.Second
	ipWindow   = 10 * time.Minute
	ipMax      = 20
	userDecay  = 15 * time.Minute
	maxKeyName = 64
)

// Throttle delays sign-in attempts; it never locks an account. Per address and username together (so a
// stranger who knows a username cannot keep its owner out): consecutive failures back off 1 s, 2 s, 4 s …
// up to 60 s, and forget themselves after 15 quiet minutes. Per address: a fixed 10-minute window that
// blocks at 20 failed attempts (successful sign-ins are not counted).
type Throttle struct{ pool *pgxpool.Pool }

// NewThrottle wraps pool.
func NewThrottle(pool *pgxpool.Pool) *Throttle { return &Throttle{pool: pool} }

// AddressKey is the throttle bucket of a client address: an IPv4 address as is, an IPv6 address as its
// /64 prefix (one subscriber owns a whole /64), and "" for text that is no address.
func AddressKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	a = a.WithZone("").Unmap()
	if a.Is4() {
		return a.String()
	}
	return netip.PrefixFrom(a, 64).Masked().String()
}

// BackoffKey names the row of one username at one address, "u:<address>|<username>"; ip is an AddressKey
// result, empty when the address is unknown (then the username alone decides). The address comes first and
// never holds a "|", so the first "|" ends it whatever the username is.
func BackoffKey(username, ip string) string { return "u:" + ip + "|" + cutName(username) }

func cutName(name string) string {
	if len(name) > maxKeyName {
		i := maxKeyName
		for i > 0 && !utf8.RuneStart(name[i]) { // never cut a rune: Postgres rejects invalid UTF-8
			i--
		}
		name = name[:i]
	}
	return name
}

func backoff(n int) time.Duration {
	if n > 6 { // 1<<5 = 32 s; past six failures the cap applies, and the shift stays small
		return maxBackoff
	}
	return min(time.Second<<(n-1), maxBackoff)
}

func (t *Throttle) row(ctx context.Context, key string) (n int, last, start time.Time, ok bool, err error) {
	err = t.pool.QueryRow(ctx, `SELECT failures, last_failure_at, window_start FROM login_throttle WHERE key = $1`, key).Scan(&n, &last, &start)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, time.Time{}, false, nil
	}
	return n, last, start, err == nil, err
}

// Wait is how long the caller must wait before an attempt is allowed; 0 means now. ip is an
// AddressKey result; empty skips the per-address check.
func (t *Throttle) Wait(ctx context.Context, username, ip string, now time.Time) (time.Duration, error) {
	var wait time.Duration
	n, last, _, ok, err := t.row(ctx, BackoffKey(username, ip))
	if err != nil {
		return 0, err
	}
	if ok && n > 0 {
		wait = backoff(n) - now.Sub(last)
	}
	if ip != "" {
		n, _, start, ok, err := t.row(ctx, "ip:"+ip)
		if err != nil {
			return 0, err
		}
		if ok && n >= ipMax {
			wait = max(wait, ipWindow-now.Sub(start))
		}
	}
	return max(wait, 0), nil
}

// Fail records a failed attempt for the address and username and, when ip is not empty, for the address.
// It must never be called for an attempt that Wait refused: a refused attempt did not run, and
// counting it would extend the block.
func (t *Throttle) Fail(ctx context.Context, username, ip string, now time.Time) error {
	tx, err := t.pool.Begin(ctx) // both counters move together, or neither does
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx,
		`INSERT INTO login_throttle (key, failures, last_failure_at, window_start) VALUES ($1, 1, $2, $2)
     ON CONFLICT (key) DO UPDATE SET
       failures = CASE WHEN $2 - login_throttle.last_failure_at > $3 * interval '1 second' THEN 1 ELSE login_throttle.failures + 1 END,
       last_failure_at = $2`,
		BackoffKey(username, ip), now, userDecay.Seconds()); err != nil {
		return err
	}
	if ip != "" {
		if _, err := tx.Exec(ctx,
			`INSERT INTO login_throttle (key, failures, last_failure_at, window_start) VALUES ($1, 1, $2, $2)
     ON CONFLICT (key) DO UPDATE SET
       failures = CASE WHEN $2 - login_throttle.window_start > $3 * interval '1 second' THEN 1 ELSE login_throttle.failures + 1 END,
       window_start = CASE WHEN $2 - login_throttle.window_start > $3 * interval '1 second' THEN $2 ELSE login_throttle.window_start END,
       last_failure_at = $2`,
			"ip:"+ip, now, ipWindow.Seconds()); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// Succeed clears this username's failures at this address only; the address's own count stays.
func (t *Throttle) Succeed(ctx context.Context, username, ip string) error {
	_, err := t.pool.Exec(ctx, `DELETE FROM login_throttle WHERE key = $1`, BackoffKey(username, ip))
	return err
}

// ClearUser clears exactly this username's failures at every address (users reset-password). It compares
// the text after the key's first "|", never a LIKE pattern: usernames may hold "_".
func (t *Throttle) ClearUser(ctx context.Context, username string) error {
	_, err := t.pool.Exec(ctx, `DELETE FROM login_throttle WHERE left(key, 2) = 'u:' AND substr(key, strpos(key, '|') + 1) = $1`, cutName(username))
	return err
}

// Prune deletes rows whose last failure is before olderThan; it returns how many.
func (t *Throttle) Prune(ctx context.Context, olderThan time.Time) (int64, error) {
	tag, err := t.pool.Exec(ctx, `DELETE FROM login_throttle WHERE last_failure_at < $1`, olderThan)
	return tag.RowsAffected(), err
}
