package users

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	sessionAbsolute = 7 * 24 * time.Hour
	sessionIdle     = 12 * time.Hour
	touchEvery      = time.Minute
)

// Session is what a valid token resolves to.
type Session struct {
	UserID               int64
	CSRF                 string
	CreatedAt, ExpiresAt time.Time
}

// Sessions is the sessions table; only sha256(token) is stored.
type Sessions struct{ pool *pgxpool.Pool }

// NewSessions wraps pool.
func NewSessions(pool *pgxpool.Pool) *Sessions { return &Sessions{pool: pool} }

func hashToken(token string) []byte { h := sha256.Sum256([]byte(token)); return h[:] }

func random256() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Create opens a session that expires at now+7d and returns the cookie token and the CSRF token.
func (s *Sessions) Create(ctx context.Context, userID int64, ua, ip string, now time.Time) (token, csrf string, err error) {
	if token, err = random256(); err != nil {
		return "", "", err
	}
	if csrf, err = random256(); err != nil {
		return "", "", err
	}
	_, err = s.pool.Exec(ctx,
		`INSERT INTO sessions (id_hash, user_id, csrf_token, created_at, last_seen_at, expires_at, user_agent, ip)
     VALUES ($1, $2, $3, $4, $4, $5, $6, $7)`,
		hashToken(token), userID, csrf, now, now.Add(sessionAbsolute), ua, ip)
	return token, csrf, err
}

// Lookup resolves token. It refuses (ok=false) an unknown or expired token, one idle over 12 h, and a
// disabled user. last_seen_at moves at most once a minute.
func (s *Sessions) Lookup(ctx context.Context, token string, now time.Time) (Session, User, bool, error) {
	id := hashToken(token)
	var (
		se       Session
		lastSeen time.Time
		u        User
	)
	err := s.pool.QueryRow(ctx,
		`SELECT s.user_id, s.csrf_token, s.created_at, s.expires_at, s.last_seen_at,
       u.id, u.username, COALESCE(u.email, ''), u.display_name, u.role, u.disabled_at IS NOT NULL, u.created_at, u.last_login_at
     FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.id_hash = $1`, id).
		Scan(&se.UserID, &se.CSRF, &se.CreatedAt, &se.ExpiresAt, &lastSeen,
			&u.ID, &u.Username, &u.Email, &u.DisplayName, &u.Role, &u.Disabled, &u.CreatedAt, &u.LastLoginAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, User{}, false, nil
	}
	if err != nil {
		return Session{}, User{}, false, err
	}
	if u.Disabled || !now.Before(se.ExpiresAt) || now.Sub(lastSeen) > sessionIdle {
		return Session{}, User{}, false, nil
	}
	if now.Sub(lastSeen) >= touchEvery {
		if _, err := s.pool.Exec(ctx, `UPDATE sessions SET last_seen_at = $2 WHERE id_hash = $1 AND last_seen_at < $2`, id, now); err != nil {
			return Session{}, User{}, false, err
		}
	}
	return se, u, true, nil
}

// Delete ends one session (sign-out).
func (s *Sessions) Delete(ctx context.Context, token string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE id_hash = $1`, hashToken(token))
	return err
}

// DeleteForUser ends every session of a user (password reset, disable).
func (s *Sessions) DeleteForUser(ctx context.Context, userID int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, userID)
	return err
}

// DeleteOthers ends every session of a user except the one holding keepToken (password change).
func (s *Sessions) DeleteOthers(ctx context.Context, userID int64, keepToken string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1 AND id_hash <> $2`, userID, hashToken(keepToken))
	return err
}

// Prune deletes sessions that are expired or idle for more than 12 h; it returns how many.
func (s *Sessions) Prune(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= $1 OR last_seen_at < $2`, now, now.Add(-sessionIdle))
	return tag.RowsAffected(), err
}
