package slackapp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func TestLearnDeclinedLearnsNothingAndCallsNoModel(t *testing.T) {
	g := newRig(t)
	g.mention("U1", "learn dihiraukan aja", "50.0")
	if got := g.texts(); len(got) != 1 || got[0] != "👍 OK — nothing learned from this thread." || len(g.learn.args) != 0 || len(g.inv.calls()) != 0 {
		t.Fatalf("posts %q, learner %v", got, g.learn.args)
	}
}

func TestLearnOutsideAThreadSaysWhereToUseIt(t *testing.T) {
	g := newRig(t)
	g.mention("U1", "learn", "")
	want := "Use `learn` inside an incident thread (reply to the alert I investigated), so I know which incident to learn from."
	if got := g.texts(); len(got) != 1 || got[0] != want || len(g.learn.args) != 0 {
		t.Fatalf("posts %q", got)
	}
}

func TestLearnReadsTheThreadAndStoresWhatHumansSaid(t *testing.T) {
	g := newRig(t)
	g.slack.SeedReplies("C1", "50.0",
		slackx.Reply{TS: "50.0", BotID: "B1", Text: "alert text"},
		slackx.Reply{TS: "50.1", User: "U1", Text: "pool habis karena timeout config baru"},
		slackx.Reply{TS: "100.9", User: "U1", Text: "<@BOT> learn"},
		slackx.Reply{TS: "101.0", User: "U2", Text: "ya itu penyebabnya, confirmed by dba"})
	g.mention("U1", "learn", "50.0")
	if len(g.learn.args) != 1 {
		t.Fatalf("learner calls %v", g.learn.args)
	}
	a := g.learn.args[0]
	if a[0] != "C1" || a[1] != "50.0" || a[2] != "U1" || a[3] != "100.9" {
		t.Errorf("args %v: channel, thread, user, trigger ts", a[:4])
	}
	if !strings.Contains(a[4], "pool habis") || !strings.Contains(a[5], "pool habis karena timeout config baru") || !strings.Contains(a[5], "confirmed by dba") || strings.Contains(a[5], "alert text") {
		t.Errorf("transcript %q / humans %q", a[4], a[5])
	}
	if got := g.texts(); len(got) != 1 || got[0] != "📚 learned" {
		t.Errorf("posts %q", got)
	}
}

func TestLearnFailuresSayWhy(t *testing.T) {
	g := newRig(t)
	g.slack.SeedReplies("C1", "50.0", slackx.Reply{TS: "50.1", User: "U1", Text: "x"})
	g.learn.err = errors.New("boom")
	g.mention("U1", "learn", "50.0")
	if got := g.texts(); got[0] != llm.UserFacingError(errors.New("boom"), llm.WorkLearn) {
		t.Errorf("posts %q", got)
	}
	// Reading the thread needs history scopes the app may not have been granted.
	g2 := newRig(t)
	g2.learn.err = errors.New("slack: missing_scope")
	g2.slack.SeedReplies("C1", "50.0", slackx.Reply{TS: "50.1", User: "U1", Text: "x"})
	g2.mention("U1", "learn", "50.0")
	if got := g2.texts(); !strings.HasPrefix(got[0], "⚠️ I can't read this thread: the Slack app is missing the `channels:history` scope") {
		t.Errorf("posts %q", got)
	}
}

func TestDigestOnDemand(t *testing.T) {
	for _, text := range []string{"digest", "health digest", "Health   Digest!", "digest ?."} {
		g := newRig(t)
		g.mention("U1", text, "")
		if got := g.texts(); len(got) != 1 || got[0] != "*🩺 Daily health*" || len(g.inv.calls()) != 0 {
			t.Errorf("%q: posts %q", text, got)
		}
	}
	g := newRig(t)
	g.mention("U1", "digest of the week dong", "")
	if len(g.inv.calls()) != 1 {
		t.Error("a sentence that merely starts with digest is a question for the model")
	}
	bad := newRig(t, func(d *Deps) {
		d.Digest = func(context.Context, time.Time) (string, error) { return "", errors.New("db down") }
	})
	bad.mention("U1", "digest", "")
	if got := bad.texts(); len(got) != 1 || got[0] != "❌ Could not build the digest — see the agent log." {
		t.Errorf("posts %q", got)
	}
}

func TestStatusCommandInAnIncidentThreadReleasesTheClaimBeforeItPosts(t *testing.T) {
	g := newRig(t)
	g.incs.byThread["C1/50.0"] = 7
	g.stat.reply = incidents.StatusReply{Text: "✅ *Marked resolved*", ClearDedup: map[string]string{"alertname": "A"}}
	var postsAtClear int
	g.app.Dedup = clearHook(func() { postsAtClear = len(g.slack.Calls()) })
	g.mention("U1", "sudah beres", "50.0")
	if got := g.texts(); len(got) != 1 || got[0] != "✅ *Marked resolved*" {
		t.Fatalf("posts %q", got)
	}
	if postsAtClear != 0 {
		t.Errorf("the claim was released after %d posts: a failed post must not hold it", postsAtClear)
	}
	if len(g.stat.got) != 1 || g.stat.got[0] != "C1/50.0/U1/resolved" || len(g.inv.calls()) != 0 {
		t.Errorf("status calls %v", g.stat.got)
	}
}

func TestStatusWordsInAThreadThatIsNoIncidentFallThroughToTheModel(t *testing.T) {
	g := newRig(t)
	g.mention("U1", "aman", "50.0")
	if len(g.inv.calls()) != 1 || len(g.stat.got) != 0 {
		t.Errorf("a thread with no incident answers the word as a question: model %d, status %v", len(g.inv.calls()), g.stat.got)
	}
}

func TestAStatusFailureSaysSoAndReleasesNothing(t *testing.T) {
	g := newRig(t)
	g.incs.byThread["C1/50.0"] = 7
	g.stat.err = errors.New("db down")
	g.mention("U1", "resolved", "50.0")
	if got := g.texts(); len(got) != 1 || got[0] != "⚠️ Could not change the incident status — check the agent logs." || len(g.dedup.cleared) != 0 {
		t.Errorf("posts %q, cleared %v", got, g.dedup.cleared)
	}
}

// JS \s: a phone keyboard's no-break space is still a space.
func TestAStatusCommandWithANoBreakSpaceIsStillOne(t *testing.T) {
	g := newRig(t)
	g.incs.byThread["C1/50.0"] = 7
	g.stat.reply = incidents.StatusReply{Text: "🚨 *Reopened*"}
	g.mention("U1", "not resolved", "50.0")
	if len(g.stat.got) != 1 || !strings.HasSuffix(g.stat.got[0], "/reopen") {
		t.Errorf("status calls %v", g.stat.got)
	}
}

func seedThreadWithTick(g *rig) {
	g.slack.SeedReplies("C1", "50.2", slackx.Reply{TS: "50.2", ThreadTS: "50.0", User: "U2", Text: "penyebabnya pool"})
	g.slack.SeedReplies("C1", "50.0", slackx.Reply{TS: "50.0", BotID: "B1", Text: "alert"}, slackx.Reply{TS: "50.2", ThreadTS: "50.0", User: "U2", Text: "penyebabnya pool"})
}

func TestATickOnAMessageInAnIncidentThreadLearnsFromIt(t *testing.T) {
	g := newRig(t)
	seedThreadWithTick(g)
	g.incs.byThread["C1/50.0"] = 7
	g.app.Reaction(ctx, slackx.Reaction{User: "U1", Name: "white_check_mark", ItemType: "message", Channel: "C1", TS: "50.2"})
	if len(g.learn.args) != 1 {
		t.Fatalf("learner calls %v", g.learn.args)
	}
	a := g.learn.args[0]
	if a[1] != "50.0" || a[2] != "U1" || a[3] != "reaction:50.2" || !strings.Contains(a[5], "penyebabnya pool") {
		t.Errorf("args %v: the thread root, the reactor, the reacted message's key, the endorsed words", a)
	}
	if got := g.texts(); len(got) != 1 || got[0] != "📚 learned" || g.slack.Of(slackx.MethodPost)[0].ThreadTS != "50.0" {
		t.Errorf("posts %q", got)
	}
}

func TestATickIsSilentOutsideAnIncidentThreadAndOnRepeats(t *testing.T) {
	g := newRig(t)
	seedThreadWithTick(g) // no incident for the thread
	g.app.Reaction(ctx, slackx.Reaction{User: "U1", Name: "white_check_mark", ItemType: "message", Channel: "C1", TS: "50.2"})
	if len(g.slack.Calls()) != 0 || len(g.learn.args) != 0 {
		t.Fatalf("a random ✅ made the bot talk: %+v", g.slack.Calls())
	}
	g.incs.byThread["C1/50.0"] = 7
	g.learn.result = "📚 Already learned this one"
	g.app.Reaction(ctx, slackx.Reaction{User: "U1", Name: "white_check_mark", ItemType: "message", Channel: "C1", TS: "50.2"})
	if len(g.slack.Calls()) != 0 || len(g.learn.args) != 1 {
		t.Errorf("a repeat ✅ must stay silent: %+v", g.slack.Calls())
	}
	for _, r := range []slackx.Reaction{{User: "U1", Name: "eyes", ItemType: "message", Channel: "C1", TS: "50.2"}, {User: "U1", Name: "white_check_mark", ItemType: "file", Channel: "C1", TS: "50.2"}} {
		g.app.Reaction(ctx, r)
	}
	if len(g.learn.args) != 1 {
		t.Error("another emoji or a file reaction learned")
	}
}

func TestTheLearnReactionIsConfigurable(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.LearnReaction = "brain" })
	seedThreadWithTick(g)
	g.incs.byThread["C1/50.0"] = 7
	g.app.Reaction(ctx, slackx.Reaction{User: "U1", Name: "white_check_mark", ItemType: "message", Channel: "C1", TS: "50.2"})
	g.app.Reaction(ctx, slackx.Reaction{User: "U1", Name: "brain", ItemType: "message", Channel: "C1", TS: "50.2"})
	if len(g.learn.args) != 1 {
		t.Errorf("learner calls %d", len(g.learn.args))
	}
}
