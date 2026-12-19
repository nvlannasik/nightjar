package digest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func at(s string) time.Time { t, _ := time.Parse(time.RFC3339, s); return t }

// memClaims is the claim and the record in memory: the same contract as Store, for tests that do not
// need Postgres.
type memClaims struct {
	mu     sync.Mutex
	days   map[string]bool
	posted map[string]string
	fail   error
}

func newMem() *memClaims { return &memClaims{days: map[string]bool{}, posted: map[string]string{}} }

func (m *memClaims) Enabled() bool { return true }
func (m *memClaims) Claim(_ context.Context, day, _ string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return false, m.fail
	}
	if m.days[day] {
		return false, nil
	}
	m.days[day] = true
	return true, nil
}
func (m *memClaims) Posted(_ context.Context, day, ts, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.posted[day] = ts + ":" + text
	return nil
}

var cfg = config.Digest{Enabled: true, Channel: "C123", Time: "08:00", TimeZone: "Asia/Jakarta"}

func sched(c Claimer, p slackx.Poster) *Scheduler {
	return &Scheduler{Cfg: cfg, Claims: c, Poster: p, Build: func(context.Context, time.Time) (string, error) { return "*🩺 Daily health*", nil }}
}

// Port of TS app/digest.test: one claim per local day.
func TestSchedulerOneClaimPerLocalDay(t *testing.T) {
	ctx, claims, slack := context.Background(), newMem(), &slackx.Fake{}
	s := sched(claims, slack)
	steps := []struct {
		now  string
		want Outcome
	}{
		{"2026-11-21T00:59:00Z", NotDue}, {"2026-11-21T01:00:00Z", Posted}, {"2026-11-21T01:05:00Z", Settled}, {"2026-11-22T01:00:00Z", Posted},
	}
	for _, st := range steps {
		if got, err := s.RunIfDue(ctx, at(st.now)); got != st.want || err != nil {
			t.Fatalf("%s: %s %v, want %s", st.now, got, err, st.want)
		}
	}
	posts := slack.Of(slackx.MethodPost)
	if len(posts) != 2 || posts[0].Channel != "C123" || posts[0].Text != "*🩺 Daily health*" {
		t.Fatalf("posts %+v", posts)
	}
	for _, p := range posts {
		if !p.NoUnfurl { // TS app/digest.ts:54 posts with unfurl_links: false
			t.Errorf("the digest must post with unfurling off: %+v", p)
		}
	}
	if claims.posted["2026-11-21"] == "" {
		t.Error("the text is kept for the dashboard's archive")
	}
	loser := sched(&memClaims{days: map[string]bool{"2026-11-21": true}, posted: map[string]string{}}, slack)
	if got, _ := loser.RunIfDue(ctx, at("2026-11-21T01:00:00Z")); got != Lost {
		t.Errorf("loser: %s", got)
	}
	if got, _ := loser.RunIfDue(ctx, at("2026-11-21T01:05:00Z")); got != Settled {
		t.Errorf("loser settles: %s", got)
	}
	if len(slack.Of(slackx.MethodPost)) != 2 {
		t.Error("the loser never posts")
	}
}

// A post that fails after the claim is logged and the day skipped: not retried by the next tick, and
// not by a restarted replica; the next day is a new claim.
func TestFailedPostIsNeverRetried(t *testing.T) {
	ctx, claims, slack := context.Background(), newMem(), &slackx.Fake{}
	slack.FailNext(slackx.MethodPost, "channel_not_found", 1)
	s := sched(claims, slack)
	if got, err := s.RunIfDue(ctx, at("2026-11-21T01:00:00Z")); got != Failed || err == nil {
		t.Fatalf("failed post: %s %v", got, err)
	}
	if got, _ := s.RunIfDue(ctx, at("2026-11-21T01:05:00Z")); got != Settled {
		t.Errorf("next tick: %s", got)
	}
	restarted := sched(claims, slack)
	if got, _ := restarted.RunIfDue(ctx, at("2026-11-21T02:00:00Z")); got != Lost {
		t.Errorf("a restart inside the window: %s", got)
	}
	if got, _ := s.RunIfDue(ctx, at("2026-11-22T01:00:00Z")); got != Posted {
		t.Errorf("next day: %s", got)
	}
	if n := len(slack.Of(slackx.MethodPost)); n != 2 { // the refused call and the next day's
		t.Errorf("%d post attempts", n)
	}
	if claims.posted["2026-11-21"] != "" {
		t.Error("nothing recorded for the failed day")
	}
}

func TestBuildFailureAfterClaimSkipsTheDay(t *testing.T) {
	ctx, claims, slack := context.Background(), newMem(), &slackx.Fake{}
	s := sched(claims, slack)
	s.Build = func(context.Context, time.Time) (string, error) { return "", errors.New("boom") }
	if got, err := s.RunIfDue(ctx, at("2026-11-21T01:00:00Z")); got != Failed || err == nil {
		t.Fatalf("%s %v", got, err)
	}
	if got, _ := sched(claims, slack).RunIfDue(ctx, at("2026-11-21T01:30:00Z")); got != Lost || len(slack.Calls()) != 0 {
		t.Error("the day is skipped")
	}
}

func TestClaimErrorLeavesTheDayUnsettled(t *testing.T) {
	ctx, claims, slack := context.Background(), newMem(), &slackx.Fake{}
	claims.fail = errors.New("db down")
	s := sched(claims, slack)
	if got, err := s.RunIfDue(ctx, at("2026-11-21T01:00:00Z")); got != Failed || err == nil {
		t.Fatalf("%s %v", got, err)
	}
	claims.fail = nil
	if got, _ := s.RunIfDue(ctx, at("2026-11-21T01:05:00Z")); got != Posted {
		t.Errorf("the next tick asks again: %s", got)
	}
}

func TestNeverAfterTheWindow(t *testing.T) {
	s := sched(newMem(), &slackx.Fake{})
	if got, _ := s.RunIfDue(context.Background(), at("2026-11-21T04:00:00Z")); got != NotDue { // 11:00 Jakarta
		t.Errorf("after the 3 h window: %s", got)
	}
}

// Run ticks on its own clock and stops cleanly on cancel, with nothing left running.
func TestRunStopsOnCancel(t *testing.T) {
	claims, slack := newMem(), &slackx.Fake{}
	s := sched(claims, slack)
	s.First, s.Every = time.Millisecond, time.Millisecond
	s.Now = func() time.Time { return at("2026-11-21T01:00:00Z") }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	deadline := time.After(5 * time.Second)
	for len(slack.Of(slackx.MethodPost)) == 0 {
		select {
		case <-deadline:
			t.Fatal("never posted")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop on cancel")
	}
	if n := len(slack.Of(slackx.MethodPost)); n != 1 {
		t.Errorf("%d posts", n)
	}
}

func TestRunIsOffWhenDisabledOrChannelless(t *testing.T) {
	for _, c := range []config.Digest{{Enabled: false, Channel: "C"}, {Enabled: true}} {
		s := sched(newMem(), &slackx.Fake{})
		s.Cfg = c
		done := make(chan struct{})
		go func() { s.Run(context.Background()); close(done) }()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("%+v should return at once", c)
		}
	}
}

// gatedPoster signals that the post began, waits for release, then behaves as Slack does with a dead ctx.
type gatedPoster struct {
	*slackx.Fake
	began, release chan struct{}
	posted         chan struct{}
}

func (g *gatedPoster) Post(ctx context.Context, _ slackx.Message) (string, error) {
	g.began <- struct{}{}
	<-g.release
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	close(g.posted)
	return "1700.0001", nil
}

// A shutdown that lands after the claim was won must not lose that day's digest.
func TestShutdownMidTickStillPosts(t *testing.T) {
	claims := newMem()
	g := &gatedPoster{Fake: &slackx.Fake{}, began: make(chan struct{}), release: make(chan struct{}), posted: make(chan struct{})}
	s := sched(claims, g)
	s.First, s.Every = time.Millisecond, time.Millisecond
	s.Now = func() time.Time { return at("2026-11-21T01:00:00Z") }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	<-g.began
	cancel()
	close(g.release)
	<-done
	select {
	case <-g.posted:
	default:
		t.Fatal("the won claim's post was cancelled by shutdown")
	}
}
