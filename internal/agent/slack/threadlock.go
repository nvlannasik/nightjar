// Package slack holds the agent's Slack-side coordination. ThreadLock is one turn per Slack
// thread ACROSS replicas: a lease (SET NX PX), renewed while the turn runs, released by a
// compare-then-delete so a late release never frees a turn another pod has since taken. A pod
// that dies leaves the thread free once its lease runs out. Every failure (no Valkey, an error,
// waiting past MaxWait) lets the turn run: a stuck thread is worse than single-pod behaviour.
package slack

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"strconv"
	"time"

	"github.com/nvlannasik/nightjar/pkg/cache"
)

const (
	keyPrefix = "threadlock"
	release   = `if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("del", KEYS[1]) else return 0 end`
	renew     = `if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("pexpire", KEYS[1], ARGV[2]) else return 0 end`
)

// Keys is the prefix the lock writes.
var Keys = []cache.KeySpace{{Prefix: keyPrefix, Holds: "which pod is running a Slack thread's turn, 60s lease"}}

// Options are the TS ThreadLockOptions; zero values take the TS defaults. Now, Sleep and Ticker
// are the injectable clock (nil = real time).
type Options struct {
	Poll, Lease, Renew, MaxWait time.Duration
	Now                         func() time.Time
	Sleep                       func(ctx context.Context, d time.Duration) error
	Ticker                      func(d time.Duration) (tick <-chan time.Time, stop func())
}

// Lock coordinates turns through Valkey. A nil cache makes Run a plain call.
type Lock struct {
	c cache.Client
	o Options
}

// NewLock fills the defaults: poll 500 ms, lease 60 s, renew 20 s, wait cap 15 min.
func NewLock(c cache.Client, o Options) *Lock {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&o.Poll, 500*time.Millisecond)
	def(&o.Lease, 60*time.Second)
	def(&o.Renew, 20*time.Second)
	def(&o.MaxWait, 15*time.Minute)
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = func(ctx context.Context, d time.Duration) error {
			select {
			case <-time.After(d):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	if o.Ticker == nil {
		o.Ticker = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(d)
			return t.C, t.Stop
		}
	}
	return &Lock{c: c, o: o}
}

func keyOf(thread string) string { return keyPrefix + ":" + thread }

// Run waits for the thread, holds it while fn runs and releases it after, also when fn panics.
// It returns fn's error, or ctx's error if ctx ends while waiting.
func (l *Lock) Run(ctx context.Context, thread string, fn func(context.Context) error) error {
	stop, err := l.acquire(ctx, thread)
	if err != nil {
		return err
	}
	defer stop()
	return fn(ctx)
}

// acquire returns the release func (a no-op when the turn runs unlocked).
func (l *Lock) acquire(ctx context.Context, thread string) (func(), error) {
	noop := func() {}
	if l.c == nil {
		return noop, nil
	}
	key, token := keyOf(thread), newToken()
	until := l.o.Now().Add(l.o.MaxWait)
	for {
		ok, err := l.c.SetNX(ctx, key, token, l.o.Lease)
		if err != nil {
			if ctx.Err() != nil { // shutting down, not a Valkey fault
				return nil, ctx.Err()
			}
			slog.Warn("[threadlock] could not take thread — serialising inside this pod only", "thread", thread, "error", err)
			return noop, nil
		}
		if ok {
			break
		}
		if !l.o.Now().Before(until) {
			slog.Warn("[threadlock] thread still held by another pod — running this turn anyway", "thread", thread, "after_s", int(l.o.MaxWait.Seconds()))
			return noop, nil
		}
		if err := l.o.Sleep(ctx, l.o.Poll); err != nil {
			return nil, err
		}
	}
	return l.hold(ctx, thread, key, token), nil
}

// hold starts the renewer and returns the release: it stops the renewer, waits for it, then does
// the compare-then-delete on a context that survives ctx's cancellation.
func (l *Lock) hold(ctx context.Context, thread, key, token string) func() {
	tick, stopTick := l.o.Ticker(l.o.Renew)
	quit, done := make(chan struct{}), make(chan struct{})
	rctx := context.WithoutCancel(ctx) // a cancelled caller ctx must not lapse the lease under a running turn
	go func() {
		defer close(done)
		for {
			select {
			case <-quit:
				return
			case <-tick:
				n, err := l.c.Eval(rctx, renew, []string{key}, token, durMs(l.o.Lease))
				if err != nil {
					slog.Warn("[threadlock] lease renewal failed", "thread", thread, "error", err)
				} else if n == 0 {
					slog.Warn("[threadlock] lease already gone at renewal — another pod may now hold the thread", "thread", thread)
				}
			}
		}
	}()
	return func() {
		close(quit)
		<-done
		stopTick()
		rctx, cancel := context.WithTimeout(rctx, 5*time.Second)
		defer cancel()
		if _, err := l.c.Eval(rctx, release, []string{key}, token); err != nil {
			slog.Warn("[threadlock] release failed — its lease expires on its own", "thread", thread, "error", err)
		}
	}
}

// Held reports whether some pod holds the thread right now; false when unknown.
func (l *Lock) Held(ctx context.Context, thread string) bool {
	if l.c == nil {
		return false
	}
	ok, err := l.c.Exists(ctx, keyOf(thread))
	return err == nil && ok
}

func durMs(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }

func newToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
