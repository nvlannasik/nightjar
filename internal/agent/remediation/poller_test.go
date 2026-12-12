package remediation

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/gitops"
)

// memChecks models remediation_checks' claim semantics on an injected clock (checks.go's SQL): an
// awaiting claim keeps its attempts, an ordinary one spends one, and a claim leases the row for 180 s.
type memChecks struct {
	xChecks
	now     *time.Time
	row     Check
	due     time.Time
	status  string
	verdict string
}

func (m *memChecks) ClaimDue(context.Context, int) []Check {
	if (m.status != "awaiting" && m.status != "pending" && m.status != "running") || m.due.After(*m.now) {
		return nil
	}
	if m.status != "awaiting" {
		m.status = "running"
		m.row.Attempts++
	}
	m.due = m.now.Add(leaseSeconds * time.Second)
	c := m.row
	c.Status = m.status
	return []Check{c}
}
func (m *memChecks) WaitMore(_ context.Context, _ int64, d time.Duration) { m.due = m.now.Add(d) }
func (m *memChecks) MarkApplied(_ context.Context, _ int64, b *gitops.PodHealth, d time.Duration) {
	m.status, m.row.Attempts, m.row.Before, m.due = "pending", 0, b, m.now.Add(d)
}
func (m *memChecks) Expire(context.Context, int64, string) { m.status = "expired" }
func (m *memChecks) Complete(_ context.Context, _ int64, v Verdict, _ string) {
	m.status, m.verdict = "done", string(v)
}

const (
	oldDeploy = `{"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"app","image":"repo:v1"}]}}}}`
	newDeploy = `{"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"app","image":"repo:v2"}]}}}}`
)

func awaitingRow(t0 time.Time) Check {
	by := t0.Add(AwaitApply)
	return Check{ID: 3, RemediationID: 7, Channel: "C1", ThreadTS: "1.1", Alertname: "A", Namespace: "ns", CreatedAt: t0, ApplyBy: &by,
		Target: Target{Namespace: "ns", Name: "app", Kind: "Deployment"}, Expect: &ApplyExpectation{Fields: []ExpectField{{Field: "app.image", Value: "repo:v2"}}}}
}

// TestUnmergedPRExpiresWithoutVerdict is Review Focus 4: an unmerged PR is re-read every 60 s without
// spending an attempt, expires after 24 h with NO verdict, and a merged one takes its baseline when it
// lands and then gets the ordinary verdict.
func TestUnmergedPRExpiresWithoutVerdict(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	now := t0
	tools := &xTools{replies: map[string]any{"k8s_get_resource": oldDeploy, "alertmanager_get_alerts": `{"groups":[]}`,
		"k8s_list_pods": `[{"name":"app-1","status":"Running","ready":true,"restarts":0}]`}}
	ck := &memChecks{now: &now, row: awaitingRow(t0), due: t0.Add(AwaitPoll), status: "awaiting"}
	r := newExec(tools, &xStore{}, ck, nil, nil, t0)
	r.Now = func() time.Time { return now }
	tick := func() Tick { return r.RunDueChecks(context.Background()) }

	var posts []Post
	for now = t0.Add(AwaitPoll); now.Before(t0.Add(AwaitApply)); now = now.Add(AwaitPoll) {
		posts = append(posts, tick().Posts...)
		if ck.row.Attempts != 0 || ck.status != "awaiting" {
			t.Fatalf("at %s: attempts=%d status=%s, want 0 and awaiting", now, ck.row.Attempts, ck.status)
		}
	}
	if len(posts) != 0 || len(tools.calls) != 1439 {
		t.Fatalf("a quiet wait: %d posts, %d reads (want 0 and one per minute, 1439)", len(posts), len(tools.calls))
	}
	now = t0.Add(AwaitApply)
	posts = tick().Posts
	if ck.status != "expired" || ck.verdict != "" || len(posts) != 1 || !strings.Contains(posts[0].Text, "GitOps change not applied") {
		t.Fatalf("status=%s verdict=%q posts=%v: expired, no verdict, said once", ck.status, ck.verdict, posts)
	}
	now = now.Add(time.Hour)
	if len(tick().Posts) != 0 {
		t.Fatal("an expired check is claimed again")
	}

	// the merged one: baseline at the moment it lands, then the ordinary verdict
	tools.replies["k8s_get_resource"] = newDeploy
	now = t0
	ck.row, ck.status, ck.due, ck.verdict = awaitingRow(t0), "awaiting", t0.Add(AwaitPoll), ""
	now = t0.Add(2 * time.Hour)
	posts = tick().Posts
	if ck.status != "pending" || ck.row.Before == nil || ck.row.Attempts != 0 || len(posts) != 1 || !strings.Contains(posts[0].Text, "GitOps change applied") {
		t.Fatalf("applied: status=%s before=%v posts=%v", ck.status, ck.row.Before, posts)
	}
	if len(tick().Posts) != 0 {
		t.Fatal("verification ran before its delay")
	}
	now = now.Add(r.verifyDelay())
	posts = tick().Posts
	if ck.verdict != "recovered" || len(posts) != 1 || !strings.Contains(posts[0].Text, "Verified — recovered") {
		t.Fatalf("verdict=%q posts=%v", ck.verdict, posts)
	}
}

// One bad row never kills the tick: a panicking tool leaves the check claimed and the sweep still runs.
func TestAPanickingCheckDoesNotKillTheTick(t *testing.T) {
	now := time.Now()
	ck := &xChecks{due: []Check{{ID: 1, Status: "running", Attempts: 1, Target: Target{Namespace: "n", Name: "a"}}}}
	st := &xStore{expired: []ExpiredCard{{ID: 5, Summary: "s"}}}
	r := newExec(panicTools{&xTools{}}, st, ck, nil, nil, now)
	tick := r.RunDueChecks(context.Background())
	if len(tick.Posts) != 0 || len(tick.Expired) != 1 || len(ck.events) != 0 {
		t.Fatalf("%+v %v", tick, ck.events)
	}
}

type panicTools struct{ *xTools }

func (panicTools) CallTool(context.Context, string, map[string]any) (string, error) { panic("boom") }
