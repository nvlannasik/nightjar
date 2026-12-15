package approval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func approveClick() slackx.Action {
	return slackx.Action{ID: blocks.ApproveRemediation, Value: "7", User: "U1", Channel: "C1", TS: "2.2", ThreadTS: "1.1"}
}

// I5: the write ran, then Slack refused the result's chat.update. The note, the orphan's backup post and the
// check still follow, and no failure text overwrites the card of an action that ran (TS's catch did; Go only).
func TestAFailedResultUpdateStillNotesBacksUpAndSchedules(t *testing.T) {
	r := newRig(&scenario{Exec: &execScript{Text: "✅ *Remediation executed*", Target: &remediation.Target{Namespace: "ns", Name: "app"},
		Backup: json.RawMessage(`{"kind":"ConfigMap"}`)}})
	r.rem.gate = func() { r.slack.FailNext(slackx.MethodUpdate, "boom", 1) } // after the progress line, before the result
	r.flow.OnAction(bg, approveClick())
	ups := r.slack.Of(slackx.MethodUpdate)
	if len(ups) != 2 || ups[1].Err == nil || ups[1].Text != "✅ *Remediation executed*" {
		t.Fatalf("updates = %+v: progress, then the refused result, and no failure card after it", ups)
	}
	if !containsNote(r.notes.calls, "✅ *Remediation executed*") {
		t.Errorf("notes = %v: the agent must hear that the action ran", r.notes.calls)
	}
	posts := r.slack.Of(slackx.MethodPost)
	if len(posts) != 1 || !strings.HasPrefix(posts[0].Text, "♻️ *Backup of the deleted object* — remediation `7`") {
		t.Errorf("posts = %+v: the backup is posted", posts)
	}
	if len(r.rem.sched) != 1 {
		t.Errorf("scheduled %v: the check is scheduled", r.rem.sched)
	}
}

// T15 (1): an unlisted user's ephemeral that Slack refuses is only logged (TS's ephemeral sits inside its try,
// so its catch would put the error on the card for everyone): no card update, nothing executed.
func TestAFailedEphemeralTouchesNothing(t *testing.T) {
	r := newRig(&scenario{Approvers: []string{"UA"}})
	r.slack.FailNext(slackx.MethodEphem, "boom", 1)
	if !r.flow.OnAction(bg, slackx.Action{ID: blocks.ApproveRemediation, Value: "7", User: "U9", Channel: "C1", TS: "2.2", ThreadTS: "1.1"}) {
		t.Fatal("the click was not handled")
	}
	if len(r.rem.execs) != 0 || len(r.slack.Of(slackx.MethodUpdate)) != 0 || len(r.slack.Of(slackx.MethodEphem)) != 1 {
		t.Errorf("execs %v, calls %+v: a refused ephemeral changes nothing else", r.rem.execs, r.slack.Calls())
	}
}

// M6: a reject whose turn the drain cut after the row flipped still lands its card and its note.
func TestACutRejectStillLandsTheCardAndTheNote(t *testing.T) {
	r := newRig(&scenario{RejectText: "🚫 Remediation rejected by <@U1>. Nothing was executed."})
	r.flow.Poster = deadCtxRefuses{r.slack}
	r.flow.Note = func(ctx context.Context, thread, note string) { // memory refuses a dead ctx too
		if ctx.Err() == nil {
			r.notes.note(ctx, thread, note)
		}
	}
	turn, cut := context.WithCancel(bg)
	r.rem.gate = cut
	r.flow.OnAction(turn, slackx.Action{ID: blocks.RejectRemediation, Value: "7", User: "U1", Channel: "C1", TS: "2.2", ThreadTS: "1.1"})
	ups := r.slack.Of(slackx.MethodUpdate)
	if len(ups) != 1 || ups[0].Err != nil || ups[0].Text != "🚫 Remediation rejected by <@U1>. Nothing was executed." {
		t.Errorf("updates = %+v", ups)
	}
	if !containsNote(r.notes.calls, "🚫 Remediation rejected") {
		t.Errorf("notes = %v", r.notes.calls)
	}
}
