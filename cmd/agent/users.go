package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/big"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/users"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/passhash"
)

const usersUsage = "usage: /app users reset-password <username> | create-admin <username>"

// runUsers is `/app users ...` (kubectl exec into the distroless image): config and the DB pool only, no
// MCP, Slack or migrations. Exit 0 done, 1 refused or failed, 2 usage.
func runUsers(args []string, out, errw io.Writer) int {
	var pool *pgxpool.Pool // closed here, so tests can hand usersCommand a pool that outlives it
	defer func() {
		if pool != nil {
			pool.Close()
		}
	}()
	return usersCommand(context.Background(), args, func(ctx context.Context) (*pgxpool.Pool, error) {
		cfg, err := config.Load()
		if err != nil {
			return nil, err
		}
		d := cfg.Incidents.DB
		if !cfg.Incidents.Enabled {
			return nil, errors.New("no database: set DB_HOST (accounts live in Postgres)")
		}
		var err2 error
		pool, err2 = db.NewPool(ctx, db.Config{Host: d.Host, Port: d.Port, User: d.User, Password: d.Password, Name: d.Name, SSLMode: d.SSLMode})
		return pool, err2
	}, out, errw)
}

// usersCommand parses first, so a usage error never opens the database. The one-time password goes to
// out only, never to a log.
func usersCommand(ctx context.Context, args []string, open func(context.Context) (*pgxpool.Pool, error), out, errw io.Writer) int {
	if len(args) != 2 || (args[0] != "reset-password" && args[0] != "create-admin") {
		fmt.Fprintln(errw, usersUsage)
		return 2
	}
	if err := users.ValidUsername(args[1]); err != nil {
		fmt.Fprintf(errw, "%v\n%s\n", err, usersUsage)
		return 2
	}
	pool, err := open(ctx)
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	do := resetPassword
	if args[0] == "create-admin" {
		do = createAdmin
	}
	pw, err := do(ctx, pool, args[1], errw)
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	fmt.Fprintf(out, "one-time password for %s: %s\n", args[1], pw)
	return 0
}

// resetPassword also clears the username's backoff, first: if anything fails, no new password is left unprinted.
func resetPassword(ctx context.Context, pool *pgxpool.Pool, name string, errw io.Writer) (string, error) {
	st := users.NewStore(pool)
	u, ok, err := st.ByUsername(ctx, name)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("no such user: %s", name)
	}
	pw, hash, err := freshPassword()
	if err != nil {
		return "", err
	}
	if err := users.NewThrottle(pool).ClearUser(ctx, name); err != nil {
		return "", err
	}
	if err := st.SetPasswordAndRevoke(ctx, u.ID, hash, ""); err != nil {
		return "", err
	}
	if u.Disabled {
		fmt.Fprintf(errw, "note: %s is disabled; an admin must re-enable them before they can sign in\n", name)
	}
	return pw, nil
}

// createAdmin is the recovery for "the bootstrap env was never set": it refuses once an active admin exists.
func createAdmin(ctx context.Context, pool *pgxpool.Pool, name string, _ io.Writer) (string, error) {
	st := users.NewStore(pool)
	n, err := st.ActiveAdmins(ctx)
	if err != nil {
		return "", err
	}
	if n > 0 {
		return "", errors.New("an active admin already exists; use reset-password")
	}
	pw, hash, err := freshPassword()
	if err != nil {
		return "", err
	}
	if _, err := st.Create(ctx, users.NewUser{Username: name, DisplayName: name, Role: "admin", PasswordHash: hash}); err != nil {
		return "", err
	}
	return pw, nil
}

func freshPassword() (pw, hash string, err error) {
	if pw, err = newPassword(); err != nil {
		return "", "", err
	}
	hash, err = passhash.Hash(pw)
	return pw, hash, err
}

const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// newPassword is 20 characters of [A-Za-z0-9]; rand.Int draws an unbiased index per character.
func newPassword() (string, error) {
	b := make([]byte, 20)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alnum))))
		if err != nil {
			return "", err
		}
		b[i] = alnum[n.Int64()]
	}
	return string(b), nil
}
