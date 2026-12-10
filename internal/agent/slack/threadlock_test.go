package slack

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/nvlannasik/nightjar/pkg/cache"
)

var ctx = context.Background()

// fakeClock: Sleep advances the clock and miniredis's TTLs together, so waits are instant.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	mr     *miniredis.Miniredis
	sleeps chan struct{}
	tick   chan time.Time
}

func newEnv(t *testing.T) (cache.Client, *miniredis.Miniredis, *fakeClock) {
	t.Helper()
	mr := miniredis.RunT(t)
	port, _ := strconv.Atoi(mr.Port())
	c, err := cache.New(ctx, cache.Config{Host: mr.Host(), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, mr, &fakeClock{now: time.Unix(1e9, 0), mr: mr, sleeps: make(chan struct{}, 1000), tick: make(chan time.Time)}
}

func (f *fakeClock) opts(o Options) Options {
	o.Now = func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now }
	o.Sleep = func(c context.Context, d time.Duration) error {
		if err := c.Err(); err != nil {
			return err
		}
		f.mu.Lock()
		f.now = f.now.Add(d)
		f.mu.Unlock()
		f.mr.FastForward(d)
		f.sleeps <- struct{}{}
		return nil
	}
	o.Ticker = func(time.Duration) (<-chan time.Time, func()) { return f.tick, func() {} }
	return o
}

func TestSecondPodWaitsForFirstTurn(t *testing.T) {
	c, _, clk := newEnv(t)
	long := Options{Lease: time.Hour} // B can only get in by A's release, never by expiry
	a, b := NewLock(c, clk.opts(long)), NewLock(c, clk.opts(long))
	var aDone atomic.Bool
	release, aIn, bRan := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	defer wg.Wait() // releases land before miniredis closes
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = a.Run(ctx, "T1", func(context.Context) error { close(aIn); <-release; aDone.Store(true); return nil })
	}()
	<-aIn
	go func() {
		defer wg.Done()
		_ = b.Run(ctx, "T1", func(context.Context) error {
			if !aDone.Load() {
				t.Error("B started before A's turn returned")
			}
			close(bRan)
			return nil
		})
	}()
	<-clk.sleeps // B polled and is waiting
	select {
	case <-bRan:
		t.Fatal("B must not start while A holds the thread")
	default:
	}
	close(release)
	<-bRan
}

func TestOtherThreadsNotBlocked(t *testing.T) {
	c, _, clk := newEnv(t)
	hold, in, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer func() { <-done }()
	go func() {
		defer close(done)
		_ = NewLock(c, clk.opts(Options{})).Run(ctx, "T1", func(context.Context) error { close(in); <-hold; return nil })
	}()
	<-in
	ran := false
	if err := NewLock(c, clk.opts(Options{})).Run(ctx, "T2", func(context.Context) error { ran = true; return nil }); err != nil || !ran {
		t.Fatal("T2 should run at once", err)
	}
	close(hold)
}

// waitTTL polls (real time, bounded) until the key's TTL equals want.
func waitTTL(t *testing.T, mr *miniredis.Miniredis, key string, want time.Duration) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if mr.TTL(key) == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("ttl %v, want %v", mr.TTL(key), want)
}

func TestRenewKeepsLeaseAlive(t *testing.T) {
	c, mr, clk := newEnv(t)
	l := NewLock(c, clk.opts(Options{Lease: 300 * time.Millisecond}))
	err := l.Run(ctx, "T1", func(context.Context) error {
		for range 3 { // three leases' worth: only renewal keeps the key
			mr.FastForward(200 * time.Millisecond)
			clk.tick <- time.Time{}
			waitTTL(t, mr, "threadlock:T1", 300*time.Millisecond)
		}
		if !l.Held(ctx, "T1") {
			t.Error("lease lost during a long turn")
		}
		return nil
	})
	if err != nil || l.Held(ctx, "T1") {
		t.Fatal("released after Run", err)
	}
}

func TestDeadPodLeaseFreesThread(t *testing.T) {
	c, mr, clk := newEnv(t)
	_ = mr.Set("threadlock:T1", "dead-pod")
	mr.SetTTL("threadlock:T1", 40*time.Millisecond)
	ran := false
	if err := NewLock(c, clk.opts(Options{})).Run(ctx, "T1", func(context.Context) error { ran = true; return nil }); err != nil || !ran {
		t.Fatal(err)
	}
	if len(clk.sleeps) == 0 {
		t.Fatal("should have waited for the dead lease")
	}
}

func TestReleaseOnlyOwnToken(t *testing.T) {
	c, mr, clk := newEnv(t)
	a := NewLock(c, clk.opts(Options{Lease: 60 * time.Millisecond}))
	_ = a.Run(ctx, "T1", func(context.Context) error {
		mr.FastForward(120 * time.Millisecond) // A's lease expired (no renewal in time)...
		_ = mr.Set("threadlock:T1", "pod-b-token")
		return nil // ...and B took the thread; A's late release must not free it
	})
	if got, _ := mr.Get("threadlock:T1"); got != "pod-b-token" {
		t.Fatalf("A deleted B's lock: %q", got)
	}
}

func TestWaitCapRunsAnyway(t *testing.T) {
	c, mr, clk := newEnv(t)
	_ = mr.Set("threadlock:T1", "stuck")
	mr.SetTTL("threadlock:T1", time.Hour)
	ran := false
	_ = NewLock(c, clk.opts(Options{MaxWait: 30 * time.Millisecond})).Run(ctx, "T1", func(context.Context) error { ran = true; return nil })
	if !ran {
		t.Fatal("turn must run past the wait cap")
	}
	if got, _ := mr.Get("threadlock:T1"); got != "stuck" {
		t.Fatal("the other pod's lock must be left alone")
	}
}

type broken struct{ cache.Client }

func (broken) SetNX(context.Context, string, string, time.Duration) (bool, error) {
	return false, errors.New("ECONNREFUSED")
}
func (broken) Exists(context.Context, string) (bool, error) { return false, errors.New("ECONNREFUSED") }

func TestNoCacheOrErrorRunsAnyway(t *testing.T) {
	for name, c := range map[string]cache.Client{"nil": nil, "broken": broken{}} {
		l, ran := NewLock(c, Options{}), false
		if err := l.Run(ctx, "T1", func(context.Context) error { ran = true; return nil }); err != nil || !ran {
			t.Fatalf("%s: ran=%v err=%v", name, ran, err)
		}
		if l.Held(ctx, "T1") {
			t.Fatalf("%s: Held must be false when unknown", name)
		}
	}
}

func TestRunReturnsFnErrorAndStopsRenewerOnPanic(t *testing.T) {
	c, mr, clk := newEnv(t)
	l := NewLock(c, clk.opts(Options{}))
	want := errors.New("turn failed")
	if err := l.Run(ctx, "T1", func(context.Context) error { return want }); err != want {
		t.Fatalf("err = %v", err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = l.Run(ctx, "T2", func(context.Context) error { panic("boom") })
	}()
	if mr.Exists("threadlock:T2") {
		t.Fatal("a panicking turn must release the thread")
	}
	select {
	case clk.tick <- time.Time{}:
		t.Fatal("renewer still running after Run returned")
	default:
	}
}

func TestCancelWhileWaiting(t *testing.T) {
	c, mr, clk := newEnv(t)
	_ = mr.Set("threadlock:T1", "other")
	mr.SetTTL("threadlock:T1", time.Hour)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	ran := false
	err := NewLock(c, clk.opts(Options{})).Run(cctx, "T1", func(context.Context) error { ran = true; return nil })
	if ran || !errors.Is(err, context.Canceled) {
		t.Fatalf("ran=%v err=%v", ran, err)
	}
}

func TestRenewSurvivesCancelledCtx(t *testing.T) {
	c, mr, clk := newEnv(t)
	l := NewLock(c, clk.opts(Options{Lease: 300 * time.Millisecond}))
	cctx, cancel := context.WithCancel(ctx)
	err := l.Run(cctx, "T1", func(context.Context) error {
		cancel() // shutdown signal; the turn keeps running
		mr.FastForward(200 * time.Millisecond)
		clk.tick <- time.Time{}
		waitTTL(t, mr, "threadlock:T1", 300*time.Millisecond)
		mr.FastForward(200 * time.Millisecond) // past the original lease: only the renewal holds it
		if v, _ := mr.Get("threadlock:T1"); v == "" {
			t.Error("lease lapsed after ctx cancel")
		}
		return nil
	})
	if err != nil || mr.Exists("threadlock:T1") {
		t.Fatal("release after Run", err)
	}
}

type logBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// A RENEW that returns 0 means the lease is gone (expired or taken): it is logged, not silent.
func TestRenewZeroWarns(t *testing.T) {
	c, mr, clk := newEnv(t)
	var logs logBuf
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	l := NewLock(c, clk.opts(Options{Lease: time.Hour}))
	err := l.Run(ctx, "T1", func(context.Context) error {
		mr.Del("threadlock:T1")
		clk.tick <- time.Time{}
		for i := 0; i < 400 && !strings.Contains(logs.String(), "lease already gone"); i++ {
			time.Sleep(5 * time.Millisecond)
		}
		return nil
	})
	if err != nil || !strings.Contains(logs.String(), `"level":"WARN"`) || !strings.Contains(logs.String(), "lease already gone") {
		t.Fatalf("err=%v logs=%s", err, logs.String())
	}
}
