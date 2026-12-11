package slackapp

import (
	"testing"

	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// SLACK_ALLOWED_USERS: being in the channel is not enough to drive the agent. A refused user gets an
// ephemeral note and nothing else: no "On it", no LLM call, no learn.

func TestMayUseAgent(t *testing.T) {
	for _, c := range []struct {
		name                       string
		allowed, oncall, approvers []string
		user                       string
		want                       bool
	}{
		{"empty allowlist is everyone", nil, []string{"U2"}, nil, "U9", true},
		{"empty allowlist, unnamed user", nil, nil, nil, "", true},
		{"listed", []string{"U1"}, nil, nil, "U1", true},
		{"on-call is admitted", []string{"U1"}, []string{"U2"}, nil, "U2", true},
		{"approver is admitted", []string{"U1"}, nil, []string{"U3"}, "U3", true},
		{"stranger", []string{"U1"}, []string{"U2"}, []string{"U3"}, "U9", false},
		{"unnamed user under an allowlist", []string{"U1"}, nil, nil, "", false},
	} {
		g := newRig(t, func(d *Deps) { d.Allowed, d.Oncall, d.Approvers = c.allowed, c.oncall, c.approvers })
		if got := g.app.MayUseAgent(c.user); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestAMentionFromOutsideTheAllowlistGetsAnEphemeralRefusalAndNothingElse(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Allowed = []string{"U1"} })
	g.mention("U9", "cek pods di sample-apps", "")
	if len(g.texts()) != 0 || len(g.inv.calls()) != 0 {
		t.Fatalf("a public reply or a model call for a refused user: %q", g.texts())
	}
	eph := g.slack.Of(slackx.MethodEphem)
	if len(eph) != 1 || eph[0].User != "U9" || eph[0].Text != deniedText {
		t.Fatalf("ephemeral %+v", eph)
	}
	// Live 2026-10-06: a top-level mention's ephemeral carried thread_ts = its own ts. Slack shows an
	// ephemeral in a thread only when that thread already has replies, so the API said ok and the user
	// saw nothing. Top-level -> channel; inside a thread -> that thread.
	if eph[0].ThreadTS != "" {
		t.Errorf("a top-level refusal carries thread_ts %q", eph[0].ThreadTS)
	}
	g.mention("U9", "cek pods", "0.9")
	if eph = g.slack.Of(slackx.MethodEphem); len(eph) != 2 || eph[1].ThreadTS != "0.9" {
		t.Errorf("a refusal inside a thread: %+v", eph)
	}
}

func TestAnAllowedUserAndOnCallGetPastTheGate(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Allowed, d.Oncall = []string{"U1"}, []string{"U2"} })
	// empty text = the greeting path, which proves the gate let it through without the agent
	g.app.Mention(ctx, slackx.Mention{User: "U1", Channel: "C1", TS: "1.1", Text: "<@BOT>"})
	g.app.Mention(ctx, slackx.Mention{User: "U2", Channel: "C1", TS: "1.2", Text: "<@BOT>"})
	if len(g.texts()) != 2 || len(g.slack.Of(slackx.MethodEphem)) != 0 {
		t.Fatalf("posts %q", g.texts())
	}
}

func TestAnEmptyAllowlistLeavesMentionsOpenToEveryone(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Oncall = []string{"U2"} })
	g.app.Mention(ctx, slackx.Mention{User: "U9", Channel: "C1", TS: "1.1", Text: "<@BOT>"})
	if got := g.texts(); len(got) != 1 || got[0] != "Hi! Describe the issue you want me to investigate." {
		t.Fatalf("posts %q", got)
	}
}

func TestATickFromOutsideTheAllowlistLearnsNothingAndSaysNothing(t *testing.T) {
	var reads *countReader
	g := newRig(t, func(d *Deps) { d.Allowed = []string{"U1"}; reads = &countReader{Reader: d.Reader}; d.Reader = reads })
	g.slack.SeedReplies("C1", "1.1", slackx.Reply{TS: "1.1", User: "U1", Text: "x"})
	g.app.Reaction(ctx, slackx.Reaction{User: "U9", Name: "white_check_mark", ItemType: "message", Channel: "C1", TS: "1.1"})
	if len(g.slack.Calls()) != 0 || len(g.learn.args) != 0 || reads.n != 0 {
		t.Fatalf("calls %+v, %d reads: the thread must not even be read", g.slack.Calls(), reads.n)
	}
}
