// Package cache is the agent's Valkey/Redis client: a small command surface (what conversation
// memory, the thread lease, in-flight and resume records use) over valkey-go. New returns a nil
// Client when Config.Host is empty; the agent's config (Config.Cache) leaves it empty unless
// MEMORY_BACKEND=redis, as the TS initRedis did, and callers then fall back to in-process state.
package cache

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/valkey-io/valkey-go"
)

// Config mirrors the REDIS_* env of the TS agent. An empty Host means "no cache" (the caller
// decides whether Valkey is enabled at all; this package only sees the result).
type Config struct {
	Host     string
	Port     int
	DB       int
	Username string
	Password string
	TLS      bool
}

// KeySpace is one key prefix a writer owns and what its keys hold. Each writing package exports a list of
// these, and the topology page shows them: the list cannot fall behind the code it describes.
type KeySpace struct{ Prefix, Holds string }

// Client is the command surface the agent needs. A missing key is (zero, false, nil), never an
// error. TTLs are whole seconds (SET EX) except SetNX, which leases in milliseconds (PX).
type Client interface {
	Get(ctx context.Context, key string) (string, bool, error)
	MGet(ctx context.Context, keys ...string) (vals []string, found []bool, err error) // same order as keys
	Set(ctx context.Context, key, value string, ttl time.Duration) error               // ttl 0 = no expiry
	SetKeepTTL(ctx context.Context, key, value string) (bool, error)                   // SET ... XX KEEPTTL; false = key gone, nothing written
	SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	Del(ctx context.Context, keys ...string) (int64, error)
	Exists(ctx context.Context, key string) (bool, error)
	TTL(ctx context.Context, key string) (int64, error) // seconds; -1 no expiry, -2 no key
	Scan(ctx context.Context, cursor uint64, match string, count int64) (next uint64, keys []string, err error)
	Eval(ctx context.Context, script string, keys []string, args ...string) (int64, error)
	Ping(ctx context.Context) error
	Close()
}

type client struct{ c valkey.Client }

// ttlSeconds rounds a sub-second positive TTL up to 1 s: EX 0 is a Redis error.
func ttlSeconds(ttl time.Duration) int64 { return int64((ttl + time.Second - 1) / time.Second) }

// New connects and pings, so an unreachable Valkey surfaces at boot. It returns (nil, nil) when
// cfg.Host is empty.
func New(ctx context.Context, cfg Config) (Client, error) {
	if cfg.Host == "" {
		return nil, nil
	}
	opt := valkey.ClientOption{
		InitAddress:  []string{net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))},
		SelectDB:     cfg.DB,
		Username:     cfg.Username,
		Password:     cfg.Password,
		DisableCache: true, // client-side caching is never wanted: threads are read across pods
	}
	if cfg.TLS {
		opt.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.Host}
	}
	vc, err := valkey.NewClient(opt)
	if err != nil {
		return nil, fmt.Errorf("valkey connect %s:%d: %w", cfg.Host, cfg.Port, err)
	}
	c := &client{vc}
	if err := c.Ping(ctx); err != nil {
		vc.Close()
		return nil, fmt.Errorf("valkey ping: %w", err)
	}
	return c, nil
}

func (c *client) Get(ctx context.Context, key string) (string, bool, error) {
	v, err := c.c.Do(ctx, c.c.B().Get().Key(key).Build()).ToString()
	if valkey.IsValkeyNil(err) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (c *client) MGet(ctx context.Context, keys ...string) ([]string, []bool, error) {
	vals, found := make([]string, len(keys)), make([]bool, len(keys))
	for i, k := range keys { // per key: valkey-go refuses a multi-slot MGET, same as DEL
		v, ok, err := c.Get(ctx, k)
		if err != nil {
			return nil, nil, err
		}
		vals[i], found[i] = v, ok
	}
	return vals, found, nil
}

func (c *client) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	cmd := c.c.B().Set().Key(key).Value(value)
	if ttl > 0 {
		return c.c.Do(ctx, cmd.ExSeconds(ttlSeconds(ttl)).Build()).Error()
	}
	return c.c.Do(ctx, cmd.Build()).Error()
}

// SetKeepTTL only overwrites a live key (XX): KEEPTTL on a missing key would create it with no
// expiry, a record nothing ever removes.
func (c *client) SetKeepTTL(ctx context.Context, key, value string) (bool, error) {
	err := c.c.Do(ctx, c.c.B().Set().Key(key).Value(value).Xx().Keepttl().Build()).Error()
	if valkey.IsValkeyNil(err) {
		return false, nil
	}
	return err == nil, err
}

func (c *client) SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	if ttl < time.Millisecond {
		return false, errors.New("SetNX needs a ttl of at least 1ms")
	}
	cmd := c.c.B().Set().Key(key).Value(value).Nx().PxMilliseconds(ttl.Milliseconds()).Build()
	err := c.c.Do(ctx, cmd).Error()
	if valkey.IsValkeyNil(err) { // key already held
		return false, nil
	}
	return err == nil, err
}

// Del deletes key by key: valkey-go refuses a multi-key DEL across hash slots, and conversation
// keys (conv:/rca:/...) never share one.
func (c *client) Del(ctx context.Context, keys ...string) (int64, error) {
	var total int64
	for _, k := range keys {
		n, err := c.c.Do(ctx, c.c.B().Del().Key(k).Build()).AsInt64()
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

func (c *client) Exists(ctx context.Context, key string) (bool, error) {
	n, err := c.c.Do(ctx, c.c.B().Exists().Key(key).Build()).AsInt64()
	return n == 1, err
}

func (c *client) TTL(ctx context.Context, key string) (int64, error) {
	return c.c.Do(ctx, c.c.B().Ttl().Key(key).Build()).AsInt64()
}

func (c *client) Scan(ctx context.Context, cursor uint64, match string, count int64) (uint64, []string, error) {
	e, err := c.c.Do(ctx, c.c.B().Scan().Cursor(cursor).Match(match).Count(count).Build()).AsScanEntry()
	return e.Cursor, e.Elements, err
}

func (c *client) Eval(ctx context.Context, script string, keys []string, args ...string) (int64, error) {
	cmd := c.c.B().Eval().Script(script).Numkeys(int64(len(keys))).Key(keys...).Arg(args...).Build()
	return c.c.Do(ctx, cmd).AsInt64()
}

func (c *client) Ping(ctx context.Context) error {
	s, err := c.c.Do(ctx, c.c.B().Ping().Build()).ToString()
	if err == nil && s != "PONG" {
		return errors.New("unexpected PING reply " + s)
	}
	return err
}

func (c *client) Close() { c.c.Close() }
