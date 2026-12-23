// Package db is the Postgres pool and the migration runner shared with the TypeScript agent.
package db

import (
	"context"
	"crypto/tls"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Config mirrors the agent's DB_* settings. Zero Max means 5 (the TS pool size).
type Config struct {
	Host, User, Password, Name string
	Port                       int
	SSLMode                    string // disable (default) | require | verify-ca | verify-full
	Max                        int32
	ConnectTimeout             time.Duration // 0 = none
	StatementTimeout           time.Duration // 0 = none; sent in the startup packet
}

// TLS maps libpq-style DB_SSL_MODE like the TS pgSsl: require encrypts without verifying the
// certificate; verify-ca and verify-full verify it. Anything else is plaintext.
func (c Config) TLS() *tls.Config {
	switch c.SSLMode {
	case "require":
		return &tls.Config{InsecureSkipVerify: true} //nolint:gosec // DB_SSL_MODE=require means no verification
	case "verify-ca", "verify-full":
		return &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}
	}
	return nil
}

// poolConfig builds the pgx config from cfg alone: ParseConfig("") also reads the PG* env vars, so
// every field the env could steer is overwritten and Fallbacks (which carries a PGHOST-derived,
// possibly TLS-off, retry target) is dropped, never a silent plaintext retry with the password.
func poolConfig(cfg Config) (*pgxpool.Config, error) {
	port := cfg.Port
	if port == 0 {
		port = 5432
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("db pool: port %d out of range 1..65535", port)
	}
	pc, err := pgxpool.ParseConfig("")
	if err != nil {
		return nil, err
	}
	cc := pc.ConnConfig
	cc.Host, cc.Port, cc.User, cc.Password, cc.Database = cfg.Host, uint16(port), cfg.User, cfg.Password, cfg.Name
	cc.Fallbacks = nil
	cc.TLSConfig = cfg.TLS()
	cc.ConnectTimeout = cfg.ConnectTimeout
	if cfg.StatementTimeout > 0 {
		cc.RuntimeParams["statement_timeout"] = strconv.FormatInt(cfg.StatementTimeout.Milliseconds(), 10)
	}
	pc.MaxConns = cfg.Max
	if pc.MaxConns <= 0 {
		pc.MaxConns = 5
	}
	return pc, nil
}

// NewPool opens the pool and pings once, so a bad config fails at startup. ConnectTimeout bounds
// the dial of each connection only, not the wait for a free pool slot (the TS
// connectionTimeoutMillis bounded both); callers bound acquire with their own context.
func NewPool(ctx context.Context, cfg Config) (*pgxpool.Pool, error) {
	pool, err := NewLazyPool(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db ping: %w", err)
	}
	return pool, nil
}

// NewLazyPool is a pool that connects when first used, with no ping: the config is checked, not the server.
// For a second pool beside one that has already proved the server answers, whose own time limits are short.
func NewLazyPool(ctx context.Context, cfg Config) (*pgxpool.Pool, error) {
	pc, err := poolConfig(cfg)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		return nil, fmt.Errorf("db pool: %w", err)
	}
	return pool, nil
}
