package slackapp

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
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
	want := "alice asks on the dashboard:\n> is &lt;!channel&gt; &amp; &lt;@U1&gt; ok? see &lt;http://x.test|y&gt; and #general\n> second line"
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
	if len(c) != 1 || c[0].Thread != "50.0" || !strings.HasSuffix(c[0].Message, "]\n"+slackEscape(text)) ||
		!strings.Contains(c[0].Message, "This thread is about the KubePodCrashLooping incident") || strings.Contains(c[0].Message, "alice") {
		t.Fatalf("the model was given %+v: the text as Slack would deliver it under the marker with the thread's alert, no name", c)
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
