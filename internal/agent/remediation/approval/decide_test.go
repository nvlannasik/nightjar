package approval

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

const alice = "dashboard:alice"

func TestApproveClaimsBeforeItAnswersAndRunsAfter(t *testing.T) {
	r := newDRig(t)
	r.tools.enter, r.tools.release = make(chan struct{}), make(chan struct{})
	id := r.propose(t, "k8s_rollout_restart")

	d, err := r.flow.Decide(context.Background(), id, alice, true)
	if err != nil || d != Executing {
		t.Fatalf("Decide = %v, %v", d, err)
	}
	<-r.tools.enter // the run has begun, and the answer is out
	if got := r.status(t, id); got != "executing" {
		t.Fatalf("status at the answer = %s: the row is claimed before the answer", got)
	}
	var by string
	_ = r.pool.QueryRow(context.Background(), `SELECT approved_by FROM remediations WHERE id=$1`, id).Scan(&by)
	if by != alice {
		t.Fatalf("approved_by = %q", by)
	}
	if ups := r.texts(slackx.MethodUpdate); len(ups) != 1 || ups[0] != "⏳ Executing remediation "+itoa(id)+" — approved by alice, on the dashboard..." {
		t.Fatalf("card before the result: %q", ups)
	}
	r.tools.release <- struct{}{}
	r.runs.Wait()

	if r.tools.count() != 1 || r.status(t, id) != "succeeded" {
		t.Fatalf("calls=%d status=%s", r.tools.count(), r.status(t, id))
	}
	ups := r.slack.Of(slackx.MethodUpdate)
	if len(ups) != 2 || ups[1].TS != "1700.2" || ups[1].Channel != "C-ALERTS" || !strings.HasPrefix(ups[1].Text, "✅ *Remediation executed*") || !strings.Contains(ups[1].Text, "approved by alice, on the dashboard") {
		t.Fatalf("result card: %+v", ups)
	}
	for _, u := range ups {
		if strings.Contains(u.Text, "<@") {
			t.Errorf("a dashboard decider became a Slack mention: %q", u.Text)
		}
		if u.Blocks == "" || strings.Contains(u.Blocks, blocks.ApproveRemediation) {
			t.Errorf("a decided card keeps no live buttons: %q", u.Blocks)
		}
	}
	if len(r.notes.calls) != 1 || r.notes.calls[0].([]any)[0] != "1700.1" {
		t.Errorf("notes = %v: one note in the card's thread", r.notes.calls)
	}
	if len(r.checks.sched) != 1 || r.checks.sched[0] != id {
		t.Errorf("checks = %v: the check is scheduled as after a click", r.checks.sched)
	}
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

func TestTheSecondDecisionIsRefusedWhoeverMadeTheFirst(t *testing.T) {
	r := newDRig(t)
	id := r.propose(t, "k8s_rollout_restart")
	if d, err := r.flow.Decide(context.Background(), id, alice, true); err != nil || d != Executing {
		t.Fatalf("first = %v, %v", d, err)
	}
	r.runs.Wait()
	for _, approve := range []bool{true, false} {
		if d, err := r.flow.Decide(context.Background(), id, "dashboard:bob", approve); err != nil || d != AlreadyDecided {
			t.Fatalf("approve=%v: %v, %v", approve, d, err)
		}
	}
	// a click in Slack after the dashboard
	click := slackx.Action{ID: blocks.ApproveRemediation, Value: itoa(id), User: "U1", Channel: "C-ALERTS", TS: "1700.2", ThreadTS: "1700.1"}
	r.flow.OnAction(context.Background(), click)
	if r.tools.count() != 1 {
		t.Fatalf("%d tool calls, want 1", r.tools.count())
	}

	// and the dashboard after a click in Slack
	id2 := r.propose(t, "k8s_delete_orphan")
	r.tools.reply = `{"backupManifest":{"kind":"ConfigMap"}}`
	click.Value = itoa(id2)
	r.flow.OnAction(context.Background(), click)
	if d, _ := r.flow.Decide(context.Background(), id2, alice, true); d != AlreadyDecided {
		t.Fatalf("after a click: %v", d)
	}
	if r.tools.count() != 2 {
		t.Fatalf("%d tool calls, want 2", r.tools.count())
	}
	if d, _ := r.flow.Decide(context.Background(), 99999, alice, true); d != NotFound {
		t.Fatalf("unknown id: %v", d)
	}
	if d, _ := r.flow.Decide(context.Background(), 99999, alice, false); d != NotFound {
		t.Fatalf("unknown id, reject: %v", d)
	}
}

// Many deciders at once: the claim, not the code around it, lets exactly one through (what -race checks).
func TestConcurrentDecisionsRunTheWriteOnce(t *testing.T) {
	r := newDRig(t)
	id := r.propose(t, "k8s_rollout_restart")
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[Decision]int{}
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := r.flow.Decide(context.Background(), id, "dashboard:u"+string(rune('a'+i)), i%2 == 0)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			got[d]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	r.runs.Wait()
	if got[AlreadyDecided] != 7 || got[Executing]+got[Rejected] != 1 {
		t.Fatalf("outcomes = %v: exactly one decides", got)
	}
	if want := got[Executing]; r.tools.count() != want {
		t.Fatalf("%d tool calls for %d approvals", r.tools.count(), want)
	}
}

func TestALateDecisionClosesTheRowAndTheCard(t *testing.T) {
	r := newDRig(t)
	id := r.propose(t, "k8s_rollout_restart")
	if _, err := r.pool.Exec(context.Background(), `UPDATE remediations SET created_at = now() - interval '16 minutes' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	d, err := r.flow.Decide(context.Background(), id, alice, true)
	r.runs.Wait()
	if err != nil || d != Expired {
		t.Fatalf("Decide = %v, %v", d, err)
	}
	if r.tools.count() != 0 {
		t.Fatal("an expired card ran")
	}
	ups := r.slack.Of(slackx.MethodUpdate)
	if len(ups) != 1 || ups[0].TS != "1700.2" || ups[0].Text != "⌛ This approval window (15 min) has passed — re-run the investigation for a fresh proposal." {
		t.Fatalf("the card: %+v", ups)
	}
	if got := r.store.ExpireStale(context.Background()); len(got) != 0 {
		t.Fatalf("the sweep still sees the row: %v", got)
	}
	if len(r.notes.calls) != 1 {
		t.Errorf("notes = %v", r.notes.calls)
	}
}

func TestRejectFlipsTheRowAndChangesTheCard(t *testing.T) {
	r := newDRig(t)
	id := r.propose(t, "k8s_rollout_restart")
	d, err := r.flow.Decide(context.Background(), id, alice, false)
	r.runs.Wait()
	if err != nil || d != Rejected || r.status(t, id) != "rejected" {
		t.Fatalf("Decide = %v, %v, %s", d, err, r.status(t, id))
	}
	if ups := r.texts(slackx.MethodUpdate); len(ups) != 1 || ups[0] != "🚫 Remediation rejected by alice, on the dashboard. Nothing was executed." {
		t.Fatalf("card: %q", ups)
	}
	if r.tools.count() != 0 || len(r.notes.calls) != 1 || len(r.checks.sched) != 0 {
		t.Errorf("a rejection runs nothing: %d calls, %d notes, %v", r.tools.count(), len(r.notes.calls), r.checks.sched)
	}
	if d, _ := r.flow.Decide(context.Background(), id, alice, false); d != AlreadyDecided {
		t.Errorf("twice: %v", d)
	}
	if d, _ := r.flow.Decide(context.Background(), id, alice, true); d != AlreadyDecided {
		t.Errorf("approve after reject: %v", d)
	}
}

func TestACardNeverRecordedFallsBackToTheIncidentsThread(t *testing.T) {
	r := newDRig(t)
	var inc int64
	if err := r.pool.QueryRow(context.Background(), `INSERT INTO incidents (alertname, rca, channel, thread_ts) VALUES ('KubePodCrashLooping', 'rca', 'C-ALERTS', '1700.1') RETURNING id`).Scan(&inc); err != nil {
		t.Fatal(err)
	}
	id, _ := r.store.Propose(context.Background(), &inc, "k8s_rollout_restart", map[string]any{"namespace": "shop", "name": "orders-api", "summary": "restart orders-api"}, "")
	if d, err := r.flow.Decide(context.Background(), id, alice, true); err != nil || d != Executing {
		t.Fatalf("Decide = %v, %v", d, err)
	}
	r.runs.Wait()
	if len(r.slack.Of(slackx.MethodUpdate)) != 0 {
		t.Fatal("there is no message to change")
	}
	posts := r.slack.Of(slackx.MethodPost)
	if len(posts) != 1 || posts[0].Channel != "C-ALERTS" || posts[0].ThreadTS != "1700.1" || !strings.HasPrefix(posts[0].Text, "✅ *Remediation executed*") {
		t.Fatalf("posts = %+v: the result goes to the incident's thread", posts)
	}
	if len(r.checks.sched) != 1 {
		t.Error("the check is scheduled all the same")
	}
}

func TestAFailedCardUpdateStopsNothing(t *testing.T) {
	r := newDRig(t)
	r.slack.FailNext(slackx.MethodUpdate, "boom", -1)
	r.tools.reply = `{"backupManifest":{"kind":"ConfigMap"}}`
	id := r.propose(t, "k8s_delete_orphan")
	if d, err := r.flow.Decide(context.Background(), id, alice, true); err != nil || d != Executing {
		t.Fatalf("Decide = %v, %v", d, err)
	}
	r.runs.Wait()
	if r.tools.count() != 1 || r.status(t, id) != "succeeded" {
		t.Fatalf("the write must run: %d calls, %s", r.tools.count(), r.status(t, id))
	}
	if len(r.notes.calls) != 1 {
		t.Errorf("notes = %v", r.notes.calls)
	}
	posts := r.texts(slackx.MethodPost)
	if len(posts) != 1 || !strings.HasPrefix(posts[0], "♻️ *Backup of the deleted object*") {
		t.Errorf("the backup follows: %q", posts)
	}
	if len(r.checks.sched) != 0 {
		t.Errorf("an orphan delete leaves no pods to check: %v", r.checks.sched)
	}
}

func TestADecisionWhileStoppingIsRefusedBeforeTheClaim(t *testing.T) {
	r := newDRig(t)
	id := r.propose(t, "k8s_rollout_restart")
	r.stopping.Store(true)
	for _, approve := range []bool{true, false} {
		if d, err := r.flow.Decide(context.Background(), id, alice, approve); !errors.Is(err, ErrStopping) || d != 0 {
			t.Fatalf("approve=%v: %v, %v", approve, d, err)
		}
	}
	if r.status(t, id) != "proposed" || r.tools.count() != 0 {
		t.Fatalf("status %s: nothing was claimed", r.status(t, id))
	}
	r.flow.Begin = nil
	if _, err := r.flow.Decide(context.Background(), id, alice, true); !errors.Is(err, ErrNoDecisions) {
		t.Fatalf("a flow nobody tracks decides nothing: %v", err)
	}
}
