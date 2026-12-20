package app

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// runSlack is a socket client that records its start and can fail for good.
type runSlack struct {
	*slackx.Fake
	started atomic.Bool
	fail    error
}

func (*runSlack) Ready() <-chan struct{} { return connected }

func (s *runSlack) Run(ctx context.Context, _ slackx.Handler) error {
	s.started.Store(true)
	if s.fail != nil {
		return s.fail
	}
	<-ctx.Done()
	return nil
}

// Run starts what TS start() started under TS's conditions (no Postgres: no poller, the digest and
// host-watch say why they are off), serves on PORT, and returns once its loops have stopped.
func TestRunStartsTheLoopsAndReturnsWhenTheyStop(t *testing.T) {
	srv := fakeMCP(t)
	l := captureLogs(t)
	port := closedPort(t)
	sl := &runSlack{Fake: &slackx.Fake{}}
	ext := external(sl.Fake)
	ext.Slack = sl
	a := build(t, env(t, srv.URL, map[string]string{"PORT": port}), ext)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	var res *http.Response
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if r, err := http.Get("http://127.0.0.1:" + port + "/health"); err == nil {
			res = r
			_ = r.Body.Close()
			break
		}
	}
	if res == nil || res.StatusCode != http.StatusOK {
		t.Fatalf("GET /health on PORT: %v", res)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run = %v after its ctx ended, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after its ctx ended")
	}
	for _, line := range []string{"Slack app started in Socket Mode", "Alert webhook: POST http://0.0.0.0:" + port + "/alert",
		"[digest] off — needs Postgres for the per-day claim (set DB_HOST)", "[host-watch] off — needs Postgres (set DB_HOST)"} {
		if !l.has(line) {
			t.Errorf("no %q in the log", line)
		}
	}
	if l.has("[remediation] verification poller") {
		t.Error("the verification poller started without Postgres")
	}
	if !sl.started.Load() {
		t.Error("the Slack socket client was not started")
	}
}

// A socket client that cannot connect is TS's failed start: every loop halts and Run returns why.
func TestRunReturnsAFailedSocketClient(t *testing.T) {
	srv := fakeMCP(t)
	sl := &runSlack{Fake: &slackx.Fake{}, fail: errors.New("invalid_auth")}
	ext := external(sl.Fake)
	ext.Slack = sl
	a := build(t, env(t, srv.URL, map[string]string{"PORT": closedPort(t)}), ext)
	done := make(chan error, 1)
	go func() { done <- a.Run(context.Background()) }()
	select {
	case err := <-done:
		if err == nil || err.Error() != "slack socket mode: invalid_auth" {
			t.Errorf("Run = %v, want the socket client's failure", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run kept going without its socket client")
	}
}

// The poll tick prunes sign-in records: throttle rows older than a day, expired sessions, each in its
// own guard so one failing (a deadlock) neither stops the other nor the tick.
func TestTickPrunesSignInRecords(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var throttleCut, sessionsAt time.Time
	a := &Agent{now: func() time.Time { return now },
		pruneThrottle: func(_ context.Context, cut time.Time) (int64, error) {
			throttleCut = cut
			return 0, errors.New("deadlock detected")
		},
		pruneSessions: func(_ context.Context, at time.Time) (int64, error) { sessionsAt = at; return 3, nil }}
	a.reconcileAndPrune(context.Background()) // the router and trace store are nil: their guards recover
	if want := now.Add(-24 * time.Hour); !throttleCut.Equal(want) {
		t.Errorf("throttle cut %v, want %v", throttleCut, want)
	}
	if !sessionsAt.Equal(now) {
		t.Errorf("sessions pruned at %v, want %v", sessionsAt, now)
	}
	(&Agent{}).reconcileAndPrune(context.Background()) // no Postgres: nothing to prune, no panic
}
