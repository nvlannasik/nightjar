// Package db is the Postgres pool and the migration runner shared with the TypeScript agent.
package db

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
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

// NewPool connects lazily-validated: it pings once so a bad config fails at startup.
func NewPool(ctx context.Context, cfg Config) (*pgxpool.Pool, error) {
	pc, err := pgxpool.ParseConfig("")
	if err != nil {
		return nil, err
	}
	port := cfg.Port
	if port == 0 {
		port = 5432
	}
	cc := pc.ConnConfig
	cc.Host, cc.Port, cc.User, cc.Password, cc.Database = cfg.Host, uint16(port), cfg.User, cfg.Password, cfg.Name //nolint:gosec // port range-checked by dial
	cc.TLSConfig = cfg.TLS()
	cc.ConnectTimeout = cfg.ConnectTimeout
	cc.DialFunc = (&net.Dialer{Timeout: cfg.ConnectTimeout}).DialContext
	if cfg.StatementTimeout > 0 {
		cc.RuntimeParams["statement_timeout"] = strconv.FormatInt(cfg.StatementTimeout.Milliseconds(), 10)
	}
	pc.MaxConns = cfg.Max
	if pc.MaxConns <= 0 {
		pc.MaxConns = 5
	}
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		return nil, fmt.Errorf("db pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db ping: %w", err)
	}
	return pool, nil
}
