package slackapp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/feedback"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func click(id, user string) slackx.Action {
	return slackx.Action{ID: id, Value: "42", User: user, Channel: "C1", TS: "9.1", ThreadTS: "9.0", Text: "✅ *Alert resolved* — `A`."}
}

func TestTheConfirmButtonStoresTheIncidentsOwnRootCauseAsHumanConfirmed(t *testing.T) {
	g := newRig(t)
	g.incs.root[42] = "pool exhausted"
	g.app.Action(ctx, click(feedback.RCAConfirm, "U1"))
	if len(g.incs.stored) != 1 || g.incs.stored[0].SlackUser != "U1" || *g.incs.stored[0].ConfirmedRootCause != "pool exhausted" || g.incs.stored[0].TriggerKey != "button:rca-confirm" {
		t.Fatalf("stored %+v", g.incs.stored)
	}
	up := g.slack.Of(slackx.MethodUpdate)
	if len(up) != 1 || up[0].TS != "9.1" || up[0].Text != "✅ *Alert resolved* — `A`." || !strings.Contains(up[0].Blocks, "<@U1> confirmed the RCA's root cause") {
		t.Errorf("the buttons give way to a line saying who answered: %+v", up)
	}
}

func TestTheCorrectButtonStoresNothingAndAsksForTheRealCause(t *testing.T) {
	g := newRig(t)
	g.app.Action(ctx, click(feedback.RCACorrect, "U1"))
	posts := g.slack.Of(slackx.MethodPost)
	if len(g.incs.stored) != 0 || len(posts) != 1 || posts[0].ThreadTS != "9.0" || !strings.HasPrefix(posts[0].Text, "<@U1> what was the real cause?") {
		t.Fatalf("stored %v posts %+v", g.incs.stored, posts)
	}
}

func TestAClickFromOutsideTheAllowlistIsToldSoPrivately(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Allowed = []string{"U1"} })
	g.incs.root[42] = "x"
	g.app.Action(ctx, click(feedback.RCAConfirm, "U9"))
	eph := g.slack.Of(slackx.MethodEphem)
	if len(g.incs.stored) != 0 || len(eph) != 1 || eph[0].Text != "Only people allowed to use the agent can confirm an RCA." {
		t.Errorf("stored %v, ephemeral %+v", g.incs.stored, eph)
	}
}

func TestAButtonTheAppDoesNotOwnGoesToTheHookOrIsDropped(t *testing.T) {
	var got []string
	g := newRig(t, func(d *Deps) {
		d.OnAction = func(_ context.Context, a slackx.Action) bool { got = append(got, a.ID+"="+a.Value); return true }
	})
	g.app.Action(ctx, click("approve_remediation", "U1"))
	if len(got) != 1 || got[0] != "approve_remediation=42" || len(g.slack.Calls()) != 0 {
		t.Errorf("hook calls %v", got)
	}
	bare := newRig(t)
	bare.app.Action(ctx, click("approve_remediation", "U1")) // no hook: nothing happens, nothing panics
}

// I1: an approved write in flight at SIGTERM must finish its row, its backup post and its check before
// main returns, so App.Wait covers a click the way it covers a turn.
func TestWaitBlocksUntilAnInFlightClickReturns(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	g := newRig(t, func(d *Deps) {
		d.OnAction = func(context.Context, slackx.Action) bool { close(entered); <-release; return true }
	})
	clicked := make(chan struct{})
	go func() { defer close(clicked); g.app.Action(ctx, click("approve_remediation", "U1")) }()
	<-entered
	waited := make(chan struct{})
	go func() { defer close(waited); g.app.Wait() }()
	select {
	case <-waited:
		t.Fatal("Wait returned while an approve click was still running")
	case <-time.After(100 * time.Millisecond): // a negative check only: Wait must still be blocked
	}
	close(release)
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after the click did")
	}
	<-clicked
}

// The dashboard's decisions join the same wait and the same drain as a click: Wait covers the run, the run's
// context ends with the drain, and nothing new may begin once the drain has ended.
func TestBeginJoinsWaitAndTheDrainAndRefusesAfterIt(t *testing.T) {
	g := newRig(t)
	rctx, done, ok := g.app.Begin(ctx)
	if !ok {
		t.Fatal("refused before any drain")
	}
	waited := make(chan struct{})
	go func() { defer close(waited); g.app.Wait() }()
	select {
	case <-waited:
		t.Fatal("Wait returned while a dashboard decision was still running")
	case <-time.After(100 * time.Millisecond):
	}
	if rctx.Err() != nil {
		t.Fatal("the decision's context was cut before the drain ended")
	}
	g.work.Drain(time.Millisecond) // ends the drain's context
	select {
	case <-rctx.Done(): // cancelled by an AfterFunc, a moment after the drain
	case <-time.After(5 * time.Second):
		t.Error("the decision's context outlives the drain")
	}
	if _, _, ok := g.app.Begin(ctx); ok {
		t.Error("a decision began after the drain")
	}
	done()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after the decision did")
	}
}
