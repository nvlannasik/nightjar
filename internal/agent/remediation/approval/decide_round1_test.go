package approval

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// After the sweep closed a lapsed row, a late decision is "expired", not "somebody decided first".
func TestADecisionAfterTheSweepIsExpiredNotDecided(t *testing.T) {
	r := newDRig(t)
	for _, approve := range []bool{true, false} {
		id := r.propose(t, "k8s_rollout_restart")
		if _, err := r.pool.Exec(context.Background(), `UPDATE remediations SET created_at = now() - interval '16 minutes' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		if got := r.store.ExpireStale(context.Background()); len(got) != 1 {
			t.Fatalf("swept %d", len(got))
		}
		d, err := r.flow.Decide(context.Background(), id, alice, approve)
		r.runs.Wait()
		if err != nil || d != Expired {
			t.Fatalf("approve=%v: %v, %v", approve, d, err)
		}
	}
	if len(r.slack.Calls()) != 0 || r.tools.count() != 0 {
		t.Errorf("the sweep changed the card already: %d Slack calls, %d tool calls", len(r.slack.Calls()), r.tools.count())
	}
	// a row a person rejected is decided, not expired
	id := r.propose(t, "k8s_rollout_restart")
	_, _ = r.flow.Decide(context.Background(), id, "dashboard:bob", false)
	r.runs.Wait()
	if d, _ := r.flow.Decide(context.Background(), id, alice, true); d != AlreadyDecided {
		t.Errorf("after a rejection: %v", d)
	}
}

type seenDecline struct {
	Remediation
	deadline bool
	cut      bool
}

func (s *seenDecline) Decline(ctx context.Context, id int64, by string) (string, remediation.ClaimKind, error) {
	_, s.deadline = ctx.Deadline()
	s.cut = ctx.Err() != nil
	return s.Remediation.Decline(ctx, id, by)
}

// The rejection runs on a bounded context a cancelled turn cannot cut.
func TestARejectionHasADeadlineAndSurvivesACutTurn(t *testing.T) {
	r := newDRig(t)
	seen := &seenDecline{Remediation: r.flow.Remediation}
	r.flow.Remediation = seen
	cut, cancel := context.WithCancel(context.Background())
	r.flow.Begin = func(ctx context.Context) (context.Context, func(), bool) {
		r.runs.Add(1)
		return cut, r.runs.Done, true
	}
	cancel()
	id := r.propose(t, "k8s_rollout_restart")
	d, err := r.flow.Decide(context.Background(), id, alice, false)
	r.runs.Wait()
	if err != nil || d != Rejected || !seen.deadline || seen.cut || r.status(t, id) != "rejected" {
		t.Fatalf("%v %v deadline=%v cut=%v status=%s", d, err, seen.deadline, seen.cut, r.status(t, id))
	}
}

type panicOnce struct {
	slackx.Poster
	n atomic.Int32
}

func (p *panicOnce) Update(ctx context.Context, m slackx.Message) error {
	if p.n.Add(1) == 1 {
		panic("card exploded")
	}
	return p.Poster.Update(ctx, m)
}

// A panic before the write (the progress card) keeps neither the write nor the row's end nor Wait from happening.
func TestAPanicBeforeTheWriteStillRunsItAndEndsTheRow(t *testing.T) {
	r := newDRig(t)
	r.flow.Poster = &panicOnce{Poster: r.slack}
	id := r.propose(t, "k8s_rollout_restart")
	if d, err := r.flow.Decide(context.Background(), id, alice, true); err != nil || d != Executing {
		t.Fatalf("%v %v", d, err)
	}
	done := make(chan struct{})
	go func() { r.runs.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait never returned")
	}
	if r.tools.count() != 1 || r.status(t, id) != "succeeded" {
		t.Fatalf("calls=%d status=%s", r.tools.count(), r.status(t, id))
	}
}

// A panic inside the decision itself still hands the tracked slot back.
func TestAPanicInTheClaimFreesTheTrackedSlot(t *testing.T) {
	r := newDRig(t)
	r.flow.Remediation = panickyClaim{r.flow.Remediation}
	func() {
		defer func() { _ = recover() }()
		_, _ = r.flow.Decide(context.Background(), 1, alice, true)
	}()
	done := make(chan struct{})
	go func() { r.runs.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the slot was never given back")
	}
}

type panickyClaim struct{ Remediation }

func (panickyClaim) Claim(context.Context, int64, string) (remediation.ClaimResult, error) {
	panic("claim exploded")
}

// A card recorded while the write ran gets the result, not a post beside live buttons.
func TestACardRecordedDuringTheWriteIsChanged(t *testing.T) {
	r := newDRig(t)
	r.tools.enter, r.tools.release = make(chan struct{}), make(chan struct{})
	var inc int64
	if err := r.pool.QueryRow(context.Background(), `INSERT INTO incidents (alertname, rca, channel, thread_ts) VALUES ('A', 'rca', 'C-ALERTS', '1700.1') RETURNING id`).Scan(&inc); err != nil {
		t.Fatal(err)
	}
	id, _ := r.store.Propose(context.Background(), &inc, "k8s_rollout_restart", map[string]any{"namespace": "shop", "name": "orders-api", "summary": "restart"}, "")
	if d, err := r.flow.Decide(context.Background(), id, alice, true); err != nil || d != Executing {
		t.Fatalf("%v %v", d, err)
	}
	<-r.tools.enter
	r.store.RecordCard(context.Background(), id, "C-ALERTS", "1700.9", "1700.1")
	r.tools.release <- struct{}{}
	r.runs.Wait()
	ups := r.slack.Of(slackx.MethodUpdate)
	if len(ups) != 1 || ups[0].TS != "1700.9" || len(r.slack.Of(slackx.MethodPost)) != 0 {
		t.Fatalf("updates %+v posts %+v", ups, r.slack.Of(slackx.MethodPost))
	}
}

// An approved write that fails, from the dashboard's door: the card shows it and the row is failed.
func TestAFailedWriteShowsOnTheCardAndEndsTheRowFailed(t *testing.T) {
	r := newDRig(t)
	r.tools.reply = "Error: forbidden by the server"
	id := r.propose(t, "k8s_rollout_restart")
	if d, err := r.flow.Decide(context.Background(), id, alice, true); err != nil || d != Executing {
		t.Fatalf("%v %v", d, err)
	}
	r.runs.Wait()
	ups := r.texts(slackx.MethodUpdate)
	if len(ups) != 2 || !strings.HasPrefix(ups[1], "❌ *Remediation failed*") || !strings.Contains(ups[1], "forbidden by the server") {
		t.Fatalf("card: %q", ups)
	}
	if r.status(t, id) != "failed" || len(r.checks.sched) != 0 {
		t.Errorf("status %s, checks %v", r.status(t, id), r.checks.sched)
	}
}
