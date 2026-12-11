package intake

import (
	"context"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
)

// followed is a merged alert whose follow-up the Worker answers for real, on the thread's queue.
func followed(t *testing.T, reply string, mut ...func(*WorkerDeps)) (*world, *rig) {
	t.Helper()
	w := newWorld(t)
	g := newRig(w, mut...)
	g.r.Followup = g.wk
	g.run.answer = reply
	g.r.Unstored().Set("100.1", parent())
	if ok, err := g.r.correlate(ctx, ccx(errorRate, serviceAlert(nil))); !ok || err != nil {
		t.Fatal(ok, err)
	}
	g.r.Wait()
	return w, g
}

func TestFollowUpIsCappedConversationOnTheLightRoute(t *testing.T) {
	w, g := followed(t, "orders-api looks like a separate problem.")
	if len(g.run.opts) != 1 {
		t.Fatalf("model runs = %d", len(g.run.opts))
	}
	o := g.run.opts[0]
	if o.Mode != loop.ModeConversation || o.Route != llm.RouteLight || o.MaxToolRounds == nil || *o.MaxToolRounds != 2 {
		t.Errorf("options = %+v: want conversation, light, MENTION_TOOL_ROUNDS=2 (not the unbounded budget the question's \"root cause\" would earn)", o)
	}
	if g.run.threads[0] != "100.1" || !strings.Contains(g.run.messages[0], "issue text body") {
		t.Errorf("asked in %q: %q", g.run.threads[0], g.run.messages[0])
	}
	if got := w.texts(); len(got) < 2 || got[len(got)-1] != "orders-api looks like a separate problem." {
		t.Errorf("posts = %q", got)
	}
	if len(g.w.open()) != 0 {
		t.Error("the follow-up was not tracked to its end")
	}
}

// TS: "a card-promise sentence is dropped from the correlation follow-up reply".
func TestACardPromiseSentenceIsDroppedFromTheFollowUpReply(t *testing.T) {
	reply := "The deletion of `devops-tools/devops-agent-redis` cannot be executed directly — it requires approval through the remediation workflow. " +
		"An action card to remove this orphaned Service will be posted for your approval shortly."
	w, _ := followed(t, reply)
	got := w.texts()
	if len(got) < 2 || !strings.HasPrefix(got[0], "🔗 *Related alert*") {
		t.Fatalf("posts = %q: the merge line, then the reply", got)
	}
	if strings.Contains(got[1], "shortly") || !strings.Contains(got[1], "cannot be executed directly") {
		t.Errorf("reply = %q", got[1])
	}
}

// The follow-up never makes a card, but a real RCA reply is not edited: a dropped sentence there
// would be a silent edit.
func TestAnRCAShapedFollowUpIsReformattedNotScrubbed(t *testing.T) {
	rca := answerOf(t, "alert-error-rate-proposal")
	w, _ := followed(t, rca, func(d *WorkerDeps) {
		d.Reformat = func(_ context.Context, text string) (string, error) {
			return "Short: same cause. A card will be posted shortly.", nil
		}
	})
	got := w.texts()
	if len(got) < 2 || !strings.Contains(got[1], "Short: same cause.") || strings.Contains(got[1], "shortly") {
		t.Fatalf("posts = %q", got)
	}
}

func TestFollowUpGroundingWarnsWithTheQuestionAsTrigger(t *testing.T) {
	w, g := followed(t, "Look at `ghost-pod` and `phantom-svc`.")
	var warn string
	for _, s := range w.texts() {
		if strings.HasPrefix(s, "⚠️ *Not backed by evidence:*") {
			warn = s
		}
	}
	if !strings.Contains(warn, "`ghost-pod`") || len(g.gates.calls) != 1 || g.gates.calls[0].Name != "grounding" {
		t.Errorf("warning %q, gates %+v", warn, g.gates.calls)
	}
	// a name the alert text itself carried is evidence, not an invention
	_, g2 := followed(t, "The issue text body names `checkout-gateway`.")
	if len(g2.gates.calls) != 0 {
		t.Errorf("a name from the alert payload was flagged: %+v", g2.gates.calls)
	}
}
