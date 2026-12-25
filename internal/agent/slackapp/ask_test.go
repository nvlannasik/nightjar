package slackapp

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

const alice = "dashboard:alice"

// ask is one question from the dashboard in thread 50.0 of channel C1, waited for.
func (g *rig) ask(thread, by, text string) Asked {
	g.t.Helper()
	got := g.askNow(thread, by, text)
	g.app.Wait()
	return got
}

func (g *rig) askNow(thread, by, text string) Asked {
	g.t.Helper()
	got, err := g.app.Ask(ctx, "C1", thread, by, text)
	if err != nil {
		g.t.Fatal(err)
	}
	return got
}

// blockTurn makes the model wait until the returned func is called; started is closed when it is asked.
func (g *rig) blockTurn() (started <-chan struct{}, release func()) {
	s, r := make(chan struct{}), make(chan struct{})
	var once sync.Once
	g.inv.do = func(context.Context, loop.InvestigateOptions) { once.Do(func() { close(s) }); <-r }
	return s, sync.OnceFunc(func() { close(r) })
}

func TestAQuestionIsPostedEscapedUnderTheNameThenItsTurnRuns(t *testing.T) {
	g := newRig(t)
	g.incs.identity = &incidentsIdentity
	text := "is <!channel> & <@U1> ok? see <http://x.test|y> and #general\nsecond line"
	var before int
	g.inv.do = func(context.Context, loop.InvestigateOptions) { before = len(g.slack.Of(slackx.MethodPost)) }
	if got := g.ask("50.0", alice, text); got != Queued {
		t.Fatalf("asked: %v", got)
	}
	posts := g.slack.Of(slackx.MethodPost)
	want := "alice asks on the dashboard:\nis &lt;!channel&gt; &amp; &lt;@U1&gt; ok? see &lt;http://x.test|y&gt; and #general\nsecond line"
	if len(posts) < 3 || posts[0].Text != want || posts[0].Channel != "C1" || posts[0].ThreadTS != "50.0" || !posts[0].NoUnfurl || !posts[0].NoUnfurlMedia {
		t.Fatalf("posts %+v: want the escaped question first, in the thread, unfurling nothing", posts)
	}
	if posts[1].Text != ":pepe-hacker: On it..." {
		t.Errorf("second post %q", posts[1].Text)
	}
	if before != 2 {
		t.Errorf("%d posts when the model was asked: the question and the On it line come first", before)
	}
	c := g.inv.calls()
	if len(c) != 1 || c[0].Thread != "50.0" || !strings.HasSuffix(c[0].Message, "]\n"+text) ||
		!strings.Contains(c[0].Message, "This thread is about the KubePodCrashLooping incident") || strings.Contains(c[0].Message, "alice") {
		t.Fatalf("the model was given %+v: the text as typed under the marker with the thread's alert, no name", c)
	}
}

func TestACommandWordIsOnlyAWordForAQuestion(t *testing.T) {
	for _, word := range []string{"learn", "status", "digest", "postmortem", "cluster tour", "resolved"} {
		g := newRig(t)
		g.incs.byThread["C1/50.0"] = 7
		if got := g.ask("50.0", alice, word); got != Queued {
			t.Fatalf("%s: %v", word, got)
		}
		if len(g.inv.calls()) != 1 || len(g.learn.args) != 0 || len(g.stat.got) != 0 || len(g.pm.drafted) != 0 {
			t.Errorf("%s: model %d, learn %v, status %v, postmortem %v: the word must reach the model and nothing else", word, len(g.inv.calls()), g.learn.args, g.stat.got, g.pm.drafted)
		}
	}
}

func TestTheAskerIsNeverASlackUserAndAnUnknownThreadStartsNothing(t *testing.T) {
	g := newRig(t)
	if _, err := g.app.Ask(ctx, "C1", "50.0", "U123", "hi"); err == nil {
		t.Error("a Slack id is not a dashboard account")
	}
	if _, err := g.app.Ask(ctx, "C1", "50.0", "dashboard:", "hi"); err == nil {
		t.Error("an empty account name")
	}
	if got, err := g.app.Ask(ctx, "", "50.0", alice, "hi"); got != Unknown || err != nil {
		t.Errorf("no channel: %v %v", got, err)
	}
	g.app.Wait()
	if len(g.slack.Calls()) != 0 || len(g.inv.calls()) != 0 {
		t.Errorf("something started: %d calls", len(g.slack.Calls()))
	}
	for _, v := range g.app.ask.open {
		t.Errorf("a slot is held: %v", v)
	}
}

func TestOneQuestionIsOpenPerThreadUntilItsTurnIsOver(t *testing.T) {
	g := newRig(t)
	started, release := g.blockTurn()
	if got := g.askNow("50.0", alice, "one"); got != Queued {
		t.Fatal(got)
	}
	<-started
	if !g.app.Answering("50.0") || g.app.Answering("51.0") {
		t.Error("Answering says which thread has an open question")
	}
	if got := g.askNow("50.0", "dashboard:bob", "two"); got != Busy {
		t.Errorf("a second question in the thread: %v, want Busy whoever asks", got)
	}
	if got := g.askNow("51.0", alice, "other thread"); got != Queued {
		t.Errorf("another thread: %v", got)
	}
	release()
	g.app.Wait()
	if g.app.Answering("50.0") {
		t.Error("still answering after the turn")
	}
	if got := g.ask("50.0", alice, "three"); got != Queued {
		t.Errorf("after the turn: %v", got)
	}
	if n := len(g.inv.calls()); n != 3 {
		t.Errorf("%d turns, want 3 (the Busy one started nothing)", n)
	}
}

func TestEveryEndOfATurnFreesTheThread(t *testing.T) {
	for name, do := range map[string]func(g *rig){
		"an error": func(g *rig) { g.inv.err = errors.New("backend down") },
		"a panic":  func(g *rig) { g.inv.do = func(context.Context, loop.InvestigateOptions) { panic("kaboom") } },
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			do(g)
			if got := g.ask("50.0", alice, "q"); got != Queued {
				t.Fatal(got)
			}
			if g.app.Answering("50.0") {
				t.Fatal("the thread stays busy")
			}
			g.inv.err, g.inv.do = nil, nil
			if got := g.ask("50.0", alice, "again"); got != Queued {
				t.Errorf("again: %v", got)
			}
		})
	}
}

func TestAFailedTurnPostsTheErrorLineAsAfterAMention(t *testing.T) {
	g := newRig(t)
	g.inv.err = errors.New("backend down")
	g.ask("50.0", alice, "q")
	got := g.texts()
	if len(got) != 3 || !strings.HasPrefix(got[0], "alice asks") || !strings.Contains(got[2], "backend down") {
		t.Fatalf("posts %q", got)
	}
}

func TestAQuestionSlackRefusesStartsNothingFreesTheThreadAndIsNotCounted(t *testing.T) {
	g := newRig(t)
	now := time.Unix(1_000_000, 0)
	g.app.Now = func() time.Time { return now }
	g.slack.FailNext(slackx.MethodPost, "channel_not_found", 1)
	got, err := g.app.Ask(ctx, "C1", "50.0", alice, "q")
	g.app.Wait()
	if err == nil || got == Queued {
		t.Fatalf("%v %v: a question that could not be posted is an error", got, err)
	}
	if len(g.inv.calls()) != 0 || len(g.slack.Of(slackx.MethodPost)) != 1 {
		t.Errorf("the turn started, or the On it line was posted: %q", g.texts())
	}
	for i := 0; i < 10; i++ { // the refused one used none of the ten
		if got := g.ask("50.0", alice, "q"); got != Queued {
			t.Fatalf("question %d: %v", i+1, got)
		}
	}
}

func TestTenQuestionsPerPersonInTenMinutes(t *testing.T) {
	g := newRig(t)
	now := time.Unix(1_000_000, 0)
	g.app.Now = func() time.Time { return now }
	for i := 0; i < 10; i++ {
		now = now.Add(time.Minute / 2)
		if got := g.ask("50.0", alice, "q"); got != Queued {
			t.Fatalf("question %d: %v", i+1, got)
		}
	}
	if got := g.ask("50.0", alice, "q"); got != Throttled {
		t.Fatalf("the eleventh: %v", got)
	}
	if got := g.ask("50.0", "dashboard:bob", "q"); got != Queued {
		t.Errorf("another person: %v", got)
	}
	if d := g.app.AskRetryAfter(alice); d <= 0 || d > 10*time.Minute {
		t.Errorf("retry after %v", d)
	}
	now = now.Add(10 * time.Minute)
	if got := g.ask("50.0", alice, "q"); got != Queued {
		t.Errorf("ten minutes on: %v", got)
	}
	if n := len(g.inv.calls()); n != 12 {
		t.Errorf("%d turns: the throttled one must start none", n)
	}
}

func TestTheLimitsDoNotGrowWithoutEnd(t *testing.T) {
	g := newRig(t)
	now := time.Unix(1_000_000, 0)
	g.app.Now = func() time.Time { return now }
	for i := 0; i < 50; i++ {
		g.ask("50.0", "dashboard:user"+string(rune('a'+i%26))+string(rune('a'+i/26)), "q")
	}
	now = now.Add(time.Hour)
	g.ask("50.0", alice, "q")
	if n := len(g.app.ask.recent); n != 1 || len(g.app.ask.open) != 0 {
		t.Errorf("%d people and %d threads remembered an hour later", n, len(g.app.ask.open))
	}
}

func TestAQuestionWaitsForAMentionRunningInTheThread(t *testing.T) {
	g := newRig(t)
	started, release := g.blockTurn()
	g.app.Mention(ctx, slackx.Mention{User: "U1", Channel: "C1", TS: "5.1", ThreadTS: "50.0", Text: "<@B> satu"})
	<-started
	if got := g.askNow("50.0", alice, "dua"); got != Queued {
		t.Fatalf("%v: a Slack turn running is not busy", got)
	}
	if n := len(g.inv.calls()); n != 1 {
		t.Fatalf("the question ran beside the mention: %d", n)
	}
	release()
	g.app.Wait()
	if c := g.inv.calls(); len(c) != 2 || !strings.HasSuffix(c[1].Message, "dua") {
		t.Errorf("%v", c)
	}
}

func TestTwoQuestionsAtOnceOneIsQueuedAndOneIsBusy(t *testing.T) {
	g := newRig(t)
	for round := 0; round < 20; round++ {
		thread := "6" + string(rune('0'+round%10)) + ".0"
		if round >= 10 {
			thread = "7" + string(rune('0'+round%10)) + ".0"
		}
		var wg sync.WaitGroup
		res := make(chan Asked, 2)
		for _, who := range []string{"dashboard:a" + thread, "dashboard:b" + thread} { // new people: the ten are not the point
			wg.Add(1)
			go func() { defer wg.Done(); res <- g.askNow(thread, who, "q") }()
		}
		wg.Wait()
		g.app.Wait()
		a, b := <-res, <-res
		if !(a == Queued && b == Busy) && !(a == Busy && b == Queued) {
			// the first turn may be over before the second asks: then both are queued, in sequence
			if !(a == Queued && b == Queued) {
				t.Fatalf("round %d: %v %v", round, a, b)
			}
		}
	}
}

func TestACallerWhoLeavesChangesNothing(t *testing.T) {
	g := newRig(t)
	gate := make(chan struct{})
	g.slack.FailIf = func(slackx.Call) error { <-gate; return nil } // Slack is slow
	rctx, leave := context.WithCancel(ctx)
	res := make(chan error, 1)
	go func() { _, err := g.app.Ask(rctx, "C1", "50.0", alice, "q"); res <- err }()
	leave()
	if err := <-res; err == nil {
		t.Error("a caller who left is told the answer is not known")
	}
	close(gate)
	g.app.Wait()
	if got := g.texts(); len(got) < 3 || !strings.HasPrefix(got[0], "alice asks") || len(g.inv.calls()) != 1 {
		t.Errorf("posts %q, model calls %d: what was started must finish", got, len(g.inv.calls()))
	}
	if g.app.Answering("50.0") {
		t.Error("still open")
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

func TestAMentionNotesTheThreadsChannelAndARefusedOneDoesNot(t *testing.T) {
	g := newRig(t)
	g.mention("U1", "pods apa aja", "77.0")
	if ch, _ := g.mem.GetChannel(ctx, "77.0"); ch != "C1" {
		t.Errorf("channel %q", ch)
	}
	g.app.Allowed = []string{"U1"}
	g.app.Mention(ctx, slackx.Mention{User: "U-no", Channel: "C9", TS: "1.1", ThreadTS: "79.0", Text: "<@B> x"})
	g.app.Wait()
	if ch, _ := g.mem.GetChannel(ctx, "79.0"); ch != "" {
		t.Errorf("a refused mention noted a channel: %q", ch)
	}
}
