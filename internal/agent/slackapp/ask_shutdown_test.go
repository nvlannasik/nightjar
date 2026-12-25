package slackapp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// gatePoster holds the posts whose text satisfies hold until open is closed or the post's ctx ends, and fails a post whose ctx has ended,
// as a real client does.
type gatePoster struct {
	slackx.Poster
	hold    func(text string) bool
	entered chan struct{}
	open    chan struct{}
}

func (p gatePoster) Post(c context.Context, m slackx.Message) (string, error) {
	if p.hold(m.Text) {
		p.entered <- struct{}{}
		select {
		case <-p.open:
		case <-c.Done():
		}
	}
	if err := c.Err(); err != nil {
		return "", err
	}
	return p.Poster.Post(c, m)
}

func newGate(g *rig, hold func(string) bool) gatePoster {
	p := gatePoster{g.slack, hold, make(chan struct{}, 4), make(chan struct{})}
	g.app.Poster = p
	return p
}

func TestACallerWhoLeavesChangesNothing(t *testing.T) {
	g := newRig(t)
	gate := newGate(g, func(s string) bool { return strings.HasPrefix(s, "alice asks") })
	rctx, leave := context.WithCancel(ctx)
	res := make(chan error, 1)
	go func() { _, err := g.app.Ask(rctx, "C1", "50.0", alice, "q"); res <- err }()
	<-gate.entered
	leave()
	if err := <-res; err == nil {
		t.Error("a caller who left is told the answer is not known")
	}
	close(gate.open)
	g.app.Wait()
	if got := g.texts(); len(got) < 3 || !strings.HasPrefix(got[0], "alice asks") || len(g.inv.calls()) != 1 {
		t.Errorf("posts %q, model calls %d: what was started must finish on the drain's context", got, len(g.inv.calls()))
	}
	if g.app.Answering("50.0") {
		t.Error("still open")
	}
}

// Tracked from the moment it is taken: a drain that cuts while the On it line is still being posted names the
// thread, once, though the turn is not linked yet (and once more when both trackings are alive).
func TestAQuestionCutBeforeItsTurnIsLinkedStillGetsTheOneNotice(t *testing.T) {
	g := newRig(t)
	fired := make(chan time.Time)
	g.work.Timer = func(time.Duration) (<-chan time.Time, func()) { return fired, func() {} }
	gate := newGate(g, func(s string) bool { return s == ":pepe-hacker: On it..." })
	res := make(chan error, 1)
	go func() { _, err := g.app.Ask(ctx, "C1", "50.0", alice, "q"); res <- err }()
	<-gate.entered
	cut := make(chan []slack.Accepted)
	go func() { cut <- g.work.Drain(40 * time.Second) }()
	select {
	case fired <- time.Now():
	case <-time.After(2 * time.Second):
		t.Fatal("the drain found nothing tracked: it ended without waiting")
	}
	cutList := <-cut
	close(gate.open)
	<-res
	g.app.Wait()
	(&slack.CutNotifier{Poster: g.slack}).Notify(context.Background(), cutList)
	n := 0
	for _, s := range g.texts() {
		if s == slack.RestartNotice[slack.KindMention] {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d restart notices in %q, want exactly one", n, g.texts())
	}
	if g.app.Answering("50.0") {
		t.Error("the thread stays busy")
	}
}

// A question the drain cuts before it stands in the thread is no 202: the caller is told it was not taken.
func TestAQuestionCutBeforeItIsPostedIsNotQueued(t *testing.T) {
	g := newRig(t)
	fired := make(chan time.Time)
	g.work.Timer = func(time.Duration) (<-chan time.Time, func()) { return fired, func() {} }
	gate := newGate(g, func(s string) bool { return strings.HasPrefix(s, "alice asks") })
	type result struct {
		got Asked
		err error
	}
	res := make(chan result, 1)
	go func() { got, err := g.app.Ask(ctx, "C1", "50.0", alice, "q"); res <- result{got, err} }()
	<-gate.entered
	cut := make(chan []slack.Accepted)
	go func() { cut <- g.work.Drain(40 * time.Second) }()
	select {
	case fired <- time.Now():
	case <-time.After(2 * time.Second):
		t.Fatal("the drain found nothing tracked: it ended without waiting")
	}
	<-cut // the gate stays shut: the held post ends on its turn's context
	r := <-res
	g.app.Wait()
	if r.got == Queued || r.err == nil {
		t.Errorf("%v %v: a cut, unposted question must not answer queued", r.got, r.err)
	}
	if len(g.inv.calls()) != 0 || len(g.slack.Of(slackx.MethodPost)) != 0 || g.app.Answering("50.0") {
		t.Errorf("something stands: %q", g.texts())
	}
}

func TestStoppingRefusesAndNothingIsTakenOrPosted(t *testing.T) {
	g := newRig(t)
	stopping := false
	g.app.Stopping = func() bool { return stopping }
	stopping = true
	if got := g.ask("50.0", alice, "q"); got != Stopping {
		t.Fatalf("while stopping: %v", got)
	}
	stopping = false
	g.work.Drain(time.Millisecond) // the drain's context ends
	if got := g.ask("50.0", alice, "q"); got != Stopping {
		t.Fatalf("after the drain: %v", got)
	}
	if len(g.slack.Calls()) != 0 || len(g.app.ask.open) != 0 || len(g.app.ask.recent) != 0 {
		t.Error("a refused question left a post, a slot or a count")
	}
	// the order of the refusals: busy before stopping
	g2 := newRig(t)
	started, release := g2.blockTurn()
	g2.askNow("50.0", alice, "q")
	<-started
	g2.app.Stopping = func() bool { return true }
	if got := g2.askNow("50.0", alice, "q"); got != Busy {
		t.Errorf("busy and stopping: %v", got)
	}
	release()
	g2.app.Wait()
}

func TestAQuestionCutByTheDrainGetsTheRestartNoticeAndFreesTheThread(t *testing.T) {
	g := newRig(t)
	fired := make(chan time.Time)
	g.work.Timer = func(time.Duration) (<-chan time.Time, func()) { return fired, func() {} }
	started := make(chan struct{})
	g.inv.do = func(c context.Context, _ loop.InvestigateOptions) { close(started); <-c.Done(); g.inv.err = c.Err() }
	g.askNow("50.0", alice, "q")
	<-started
	res := make(chan []slack.Accepted)
	go func() { res <- g.work.Drain(40 * time.Second) }()
	fired <- time.Now()
	cut := <-res
	g.app.Wait()
	(&slack.CutNotifier{Poster: g.slack}).Notify(context.Background(), cut)
	got := g.texts()
	if len(got) != 3 || got[2] != slack.RestartNotice[slack.KindMention] {
		t.Fatalf("posts %q: the question, On it, then the one restart notice", got)
	}
	if g.app.Answering("50.0") {
		t.Error("the thread stays busy after a cut")
	}
}
