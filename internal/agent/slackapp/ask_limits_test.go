package slackapp

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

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

// The turn is held, so the first question is still open when the second is taken: exactly one is queued.
func TestTwoQuestionsAtOnceOneIsQueuedAndOneIsBusy(t *testing.T) {
	for round := 0; round < 20; round++ {
		g := newRig(t)
		started, release := g.blockTurn()
		res := make(chan Asked, 2)
		var wg sync.WaitGroup
		for _, who := range []string{alice, "dashboard:bob"} {
			wg.Add(1)
			go func() { defer wg.Done(); res <- g.askNow("50.0", who, "q") }()
		}
		wg.Wait()
		<-started
		a, b := <-res, <-res
		release()
		g.app.Wait()
		if !(a == Queued && b == Busy) && !(a == Busy && b == Queued) {
			t.Fatalf("round %d: %v %v, want one Queued and one Busy", round, a, b)
		}
		if n := len(g.inv.calls()); n != 1 {
			t.Fatalf("round %d: %d turns", round, n)
		}
	}
}

// failLater refuses every post that is a part of the question after the first.
type failLater struct{ slackx.Poster }

func (p failLater) Post(c context.Context, m slackx.Message) (string, error) {
	if strings.HasPrefix(m.Text, "> ") {
		return "", errors.New("msg_too_long")
	}
	return p.Poster.Post(c, m)
}

// A later part Slack refuses is logged: the question stands partly and its turn still runs.
func TestALaterPartSlackRefusesStillRunsTheTurn(t *testing.T) {
	g := newRig(t)
	g.app.Poster = failLater{g.slack}
	text := strings.Repeat("a", 4000)
	if got := g.ask("50.0", alice, text); got != Queued {
		t.Fatalf("%v", got)
	}
	g.app.Wait()
	if len(g.inv.calls()) != 1 {
		t.Errorf("%d model calls: the turn must run with the whole question", len(g.inv.calls()))
	}
}
