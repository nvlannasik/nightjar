package watch

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// gatedPoster signals that a post began, waits for release, then behaves as Slack does with a dead ctx.
type gatedPoster struct {
	*slackx.Fake
	began, release chan struct{}
	posted         chan struct{}
}

func (g *gatedPoster) Post(ctx context.Context, _ slackx.Message) (string, error) {
	g.began <- struct{}{}
	<-g.release
	if ctx.Err() != nil {
		return "", errors.New("post: " + ctx.Err().Error())
	}
	close(g.posted)
	return "1700.0001", nil
}

// A shutdown that lands after ClaimSilent must not strand the claim: the tick finishes its post.
func TestShutdownMidTickStillAnnounces(t *testing.T) {
	s := newStore()
	s.add("master2", t0, master())
	now := t0
	g := &gatedPoster{Fake: &slackx.Fake{}, began: make(chan struct{}), release: make(chan struct{}), posted: make(chan struct{})}
	w := New(s, g, Config{Enabled: true, SilentMinutes: 5, AlertChannel: "C1", HasDB: true, Tokens: 1, Now: func() time.Time { return now }})
	w.interval = time.Millisecond
	now = t0.Add(10 * time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	<-g.began // the claim is committed, the post is in flight
	cancel()
	close(g.release)
	<-done
	select {
	case <-g.posted:
	default:
		t.Fatal("the in-flight tick's post was cancelled by shutdown")
	}
	if h := s.hosts["master2"]; h.ts == nil {
		t.Fatalf("silence never recorded as announced: %+v", h)
	}
}
