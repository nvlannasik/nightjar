// Package users is the Postgres side of dashboard accounts: users, sessions and the sign-in throttle
// (migration 028). Every method's ctx carries a deadline from the caller; the stores add none (the
// API middleware gives each request 10 s). Session and throttle logic takes `now` as a parameter; the
// only clock read here is the database's now() for created_at, updated_at and last_login_at.
package users

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrUsernameTaken = errors.New("users: username taken")
	ErrEmailTaken    = errors.New("users: email taken")
	ErrNotFound      = errors.New("users: not found")
	ErrLastAdmin     = errors.New("users: would leave no active admin")
)

// User is a dashboard account. Email is "" for NULL.
type User struct {
	ID                                 int64
	Username, Email, DisplayName, Role string
	Disabled                           bool
	CreatedAt                          time.Time
	LastLoginAt                        *time.Time
	PasswordHash                       string
}

// NewUser is the input of Create.
type NewUser struct {
	Username, Email, DisplayName, Role, PasswordHash string
	CreatedBy                                        *int64
}

// Patch changes the non-nil fields; Email pointing at "" clears it.
type Patch struct {
	DisplayName, Email, Role *string
	Disabled                 *bool
}

// Store is the users table.
type Store struct{ pool *pgxpool.Pool }

// NewStore wraps pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

const userCols = `id, username, COALESCE(email, ''), display_name, role, disabled_at IS NOT NULL, created_at, last_login_at, password_hash`

func scanUser(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.Email, &u.DisplayName, &u.Role, &u.Disabled, &u.CreatedAt, &u.LastLoginAt, &u.PasswordHash)
	return u, err
}

// mapUnique turns the two unique violations into their sentinel errors.
func mapUnique(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		if pgErr.ConstraintName == "users_email_lower" {
			return ErrEmailTaken
		}
		return ErrUsernameTaken
	}
	return err
}

// Count is the number of users (the first-admin check).
func (s *Store) Count(ctx context.Context) (n int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return
}

// ActiveAdmins counts enabled admins (the last-admin guard).
func (s *Store) ActiveAdmins(ctx context.Context) (n int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE role = 'admin' AND disabled_at IS NULL`).Scan(&n)
	return
}

// Create inserts a user; an empty Email is stored as NULL.
func (s *Store) Create(ctx context.Context, nu NewUser) (User, error) {
	u, err := scanUser(s.pool.QueryRow(ctx,
		`INSERT INTO users (username, email, display_name, role, password_hash, created_by)
     VALUES ($1, NULLIF($2, ''), $3, $4, $5, $6) RETURNING `+userCols,
		nu.Username, strings.ToLower(nu.Email), nu.DisplayName, nu.Role, nu.PasswordHash, nu.CreatedBy))
	return u, mapUnique(err)
}

func (s *Store) one(ctx context.Context, where string, arg any) (User, bool, error) {
	u, err := scanUser(s.pool.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE `+where, arg))
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, false, nil
	}
	return u, err == nil, err
}

// ByUsername finds a user by exact username.
func (s *Store) ByUsername(ctx context.Context, name string) (User, bool, error) {
	return s.one(ctx, `username = $1`, name)
}

// ByID finds a user by id.
func (s *Store) ByID(ctx context.Context, id int64) (User, bool, error) {
	return s.one(ctx, `id = $1`, id)
}

// List is every user, oldest first.
func (s *Store) List(ctx context.Context) ([]User, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// adminLock serializes updates that could remove an admin; the guard's count then sees committed rows.
const adminLock = 4_028_001

// Update applies p; ErrNotFound for an unknown id, ErrLastAdmin when it would demote or disable the
// only active admin. The check and the update run in one transaction behind an advisory lock: a single
// statement is not enough, because two concurrent ones each count the other admin as still active.
func (s *Store) Update(ctx context.Context, id int64, p Patch) (User, error) {
	if p.Email != nil {
		e := strings.ToLower(*p.Email)
		p.Email = &e
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, adminLock); err != nil {
		return User{}, err
	}
	u, err := scanUser(tx.QueryRow(ctx,
		`UPDATE users SET
       display_name = COALESCE($2, display_name),
       email = CASE WHEN $3::text IS NULL THEN email ELSE NULLIF($3, '') END,
       role = COALESCE($4, role),
       disabled_at = CASE WHEN $5::bool IS NULL THEN disabled_at WHEN $5 THEN COALESCE(disabled_at, now()) END,
       updated_at = now()
     WHERE id = $1 AND (
       NOT (role = 'admin' AND disabled_at IS NULL AND (($4::text IS NOT NULL AND $4 <> 'admin') OR COALESCE($5::bool, false)))
       OR EXISTS (SELECT 1 FROM users WHERE role = 'admin' AND disabled_at IS NULL AND id <> $1))
     RETURNING `+userCols,
		id, p.DisplayName, p.Email, p.Role, p.Disabled))
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`, id).Scan(&exists); err != nil {
			return User{}, err
		}
		if exists {
			return User{}, ErrLastAdmin
		}
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, mapUnique(err)
	}
	return u, tx.Commit(ctx)
}

// SetPassword stores a new hash of the same password (a rehash); a new password goes through SetPasswordAndRevoke.
func (s *Store) SetPassword(ctx context.Context, id int64, hash string) error {
	_, err := s.pool.Exec(ctx, `UPDATE users SET password_hash = $2, updated_at = now() WHERE id = $1`, id, hash)
	return err
}

// SetPasswordAndRevoke stores a new password's hash and ends the user's sessions, except the one holding
// keepToken ("" keeps none). One statement, so a failure in between cannot leave the old sessions alive.
func (s *Store) SetPasswordAndRevoke(ctx context.Context, id int64, hash, keepToken string) error {
	_, err := s.pool.Exec(ctx,
		`WITH revoked AS (DELETE FROM sessions WHERE user_id = $1 AND id_hash <> $3)
     UPDATE users SET password_hash = $2, updated_at = now() WHERE id = $1`, id, hash, hashToken(keepToken))
	return err
}

// TouchLogin stamps last_login_at.
func (s *Store) TouchLogin(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE users SET last_login_at = now() WHERE id = $1`, id)
	return err
}
