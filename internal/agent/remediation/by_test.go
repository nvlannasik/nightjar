package remediation

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestMentionIsASlackMentionOnlyForASlackId(t *testing.T) {
	if got := Mention("U123"); got != "<@U123>" {
		t.Errorf("a Slack id: %q", got)
	}
	by := DashboardUser("alice")
	if by != "dashboard:alice" {
		t.Fatalf("DashboardUser = %q", by)
	}
	if got := Mention(by); got != "alice, on the dashboard" || strings.Contains(got, "<@") {
		t.Errorf("a dashboard decider: %q", got)
	}
	if n, ok := DashboardName(by); !ok || n != "alice" {
		t.Errorf("DashboardName = %q, %v", n, ok)
	}
	if _, ok := DashboardName("U123"); ok {
		t.Error("a Slack id is no dashboard user")
	}
	if _, ok := DashboardName("dashboard:"); ok {
		t.Error("an empty name is none")
	}
}

// Every text that named the approver says "alice, on the dashboard" for a dashboard decider and keeps <@id> for Slack.
func TestTextsNameADashboardDecider(t *testing.T) {
	by := DashboardUser("alice")
	if got := ProgressText(7, by); got != "⏳ Executing remediation 7 — approved by alice, on the dashboard..." {
		t.Errorf("progress: %q", got)
	}
	if got := ProgressText(7, "U1"); got != "⏳ Executing remediation 7 — approved by <@U1>..." {
		t.Errorf("progress for Slack: %q", got)
	}
	st := &xStore{claim: ClaimResult{Kind: ClaimWon, Action: "k8s_rollout_restart", Params: map[string]any{"namespace": "shop", "name": "orders-api", "summary": "restart orders-api"}}}
	r := newExec(&xTools{replies: map[string]any{"k8s_rollout_restart": "ok"}}, st, &xChecks{}, nil, nil, time.Now())
	out, _ := r.Execute(context.Background(), 7, by)
	if !strings.Contains(out.Text, "(approved by alice, on the dashboard)") || strings.Contains(out.Text, "<@") {
		t.Errorf("executed: %q", out.Text)
	}
	if got := prOpened("GitOps PR opened", "x", by, "https://ghe/pr/1", nil, nil); !strings.Contains(got, "(approved by alice, on the dashboard)") {
		t.Errorf("pr: %q", got)
	}
	st.flipped = true
	if got, _ := r.Reject(context.Background(), 7, by); got != "🚫 Remediation rejected by alice, on the dashboard. Nothing was executed." {
		t.Errorf("reject: %q", got)
	}
}

// Claim and Run are Execute taken apart: the claim answers before anything runs, and only a won claim runs.
func TestClaimThenRunIsExecute(t *testing.T) {
	pool := newDB(t)
	s := NewStore(pool)
	ctx := context.Background()
	tools := &xTools{replies: map[string]any{"k8s_rollout_restart": "restarted"}}
	r := newExec(tools, s, NewCheckStore(pool), nil, nil, time.Now())
	id := seedRem(t, s, nil, "", "k8s_rollout_restart:shop/orders-api")

	claim, err := r.Claim(ctx, id, DashboardUser("alice"))
	if err != nil || claim.Kind != ClaimWon {
		t.Fatalf("claim = %+v, %v", claim, err)
	}
	if len(tools.calls) != 0 {
		t.Fatal("the claim ran the tool")
	}
	if got := scalar[string](t, pool, `SELECT status FROM remediations WHERE id=$1`, id); got != "executing" {
		t.Fatalf("status after the claim = %s", got)
	}
	if again, _ := r.Claim(ctx, id, "U1"); again.Kind != ClaimTaken {
		t.Fatalf("a second claim = %v", again.Kind)
	}
	out := r.Run(ctx, id, DashboardUser("alice"), claim)
	if len(tools.calls) != 1 || !strings.HasPrefix(out.Text, "✅ *Remediation executed*") {
		t.Fatalf("run: %d calls, %q", len(tools.calls), out.Text)
	}
	if scalar[string](t, pool, `SELECT status FROM remediations WHERE id=$1`, id) != "succeeded" ||
		scalar[string](t, pool, `SELECT approved_by FROM remediations WHERE id=$1`, id) != "dashboard:alice" {
		t.Error("the row records the run and the decider")
	}
}

// Run is exported, so it refuses on its own what is not a won claim: it never reaches the tool.
func TestRunRefusesAClaimNobodyWon(t *testing.T) {
	tools := &xTools{}
	r := newExec(tools, &xStore{}, &xChecks{}, nil, nil, time.Now())
	for _, k := range []ClaimKind{ClaimNone, ClaimExpired, ClaimTaken} {
		out := r.Run(context.Background(), 7, "dashboard:alice", ClaimResult{Kind: k, Action: "k8s_rollout_restart", Params: map[string]any{"namespace": "shop", "name": "orders-api"}})
		if out.Text != RefusalText(k) || len(tools.calls) != 0 {
			t.Fatalf("kind %v: %q, %d calls", k, out.Text, len(tools.calls))
		}
	}
}

type boomTools struct{ *xTools }

func (boomTools) CallTool(context.Context, string, map[string]any) (string, error) { panic("boom") }

// A panic in the run must not leave the row executing: the sweeper would only call it stuck after 15 minutes.
func TestRunRecoversAPanicAndFinishesTheRow(t *testing.T) {
	pool := newDB(t)
	s := NewStore(pool)
	r := newExec(boomTools{&xTools{}}, s, NewCheckStore(pool), nil, nil, time.Now())
	id := seedRem(t, s, nil, "", "k8s_rollout_restart:shop/orders-api")
	claim, _ := r.Claim(context.Background(), id, "dashboard:alice")
	out := r.Run(context.Background(), id, "dashboard:alice", claim)
	if !strings.HasPrefix(out.Text, "❌ *Remediation failed*") {
		t.Fatalf("text = %q", out.Text)
	}
	if got := scalar[string](t, pool, `SELECT status FROM remediations WHERE id=$1`, id); got != "failed" {
		t.Fatalf("status = %s, want failed", got)
	}
}

func TestPlaceIsTheCardsElseTheIncidentsThread(t *testing.T) {
	pool := newDB(t)
	s := NewStore(pool)
	ctx := context.Background()
	exec(t, pool, `INSERT INTO incidents (alertname, rca, channel, thread_ts) VALUES ('KubePodCrashLooping', 'rca', 'C-ALERTS', '1700.1')`)
	inc := scalar[int64](t, pool, `SELECT id FROM incidents`)
	id := seedRem(t, s, &inc, "", "t1")

	ch, ts, th, err := s.Place(ctx, id)
	if err != nil || ch != "C-ALERTS" || ts != "" || th != "1700.1" {
		t.Fatalf("no card recorded: %q %q %q %v", ch, ts, th, err)
	}
	s.RecordCard(ctx, id, "C-CARD", "1700.2", "1700.0")
	ch, ts, th, err = s.Place(ctx, id)
	if err != nil || ch != "C-CARD" || ts != "1700.2" || th != "1700.0" {
		t.Fatalf("a recorded card: %q %q %q %v", ch, ts, th, err)
	}
	exec(t, pool, `UPDATE remediations SET card_ts = NULL WHERE id = $1`, id) // a channel with no message: not a card
	ch, ts, th, err = s.Place(ctx, id)
	if err != nil || ch != "C-ALERTS" || ts != "" || th != "1700.1" {
		t.Fatalf("a half-recorded card: %q %q %q %v", ch, ts, th, err)
	}
	loose := seedRem(t, s, nil, "", "t2") // a mention-driven one with no card: nowhere to say anything
	if ch, ts, th, err = s.Place(ctx, loose); err != nil || ch != "" || ts != "" || th != "" {
		t.Fatalf("nowhere: %q %q %q %v", ch, ts, th, err)
	}
	if ch, _, _, err = s.Place(ctx, 99999); err != nil || ch != "" {
		t.Fatalf("no such row: %q %v", ch, err)
	}
}

func TestDeclineSaysWhoFlippedAndWhoWasLate(t *testing.T) {
	pool := newDB(t)
	s := NewStore(pool)
	ctx := context.Background()
	id := seedRem(t, s, nil, "", "t")
	if k, err := s.Decline(ctx, id, "dashboard:alice"); k != ClaimWon || err != nil {
		t.Fatalf("first = %v, %v", k, err)
	}
	if k, _ := s.Decline(ctx, id, "U1"); k != ClaimTaken {
		t.Errorf("second = %v, want taken", k)
	}
	if k, _ := s.Decline(ctx, 99999, "U1"); k != ClaimNone {
		t.Errorf("unknown = %v, want none", k)
	}
	if scalar[string](t, pool, `SELECT approved_by FROM remediations WHERE id=$1`, id) != "dashboard:alice" {
		t.Error("the loser does not overwrite the decider")
	}
	if r, _ := s.ClaimForExecution(ctx, id, "U2"); r.Kind != ClaimTaken {
		t.Error("a rejected card cannot be approved")
	}
}
