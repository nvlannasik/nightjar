package incidents

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// rem is one remediation of an incident: its status, how long ago it was created, and its check (nil: none).
type rem struct {
	status string
	age    time.Duration
	check  *chk
}

type chk struct {
	status  string
	verdict *string
	due     time.Time
}

func at() time.Time { return time.Now().Add(-time.Hour).Truncate(time.Microsecond) }

// seedProgress inserts an incident with its remediations (oldest first) and returns its id and the
// created_at of each remediation.
func seedProgress(t *testing.T, pool *pgxpool.Pool, resolved bool, parent *int64, rems ...rem) (int64, []time.Time) {
	t.Helper()
	id := seed(t, pool, `INSERT INTO incidents (alertname, rca, parent_id, resolved_at) VALUES ('orders-api', 'r', $1, CASE WHEN $2 THEN now() END) RETURNING id`, parent, resolved)
	var created []time.Time
	for _, r := range rems {
		c := time.Now().Add(-r.age).Truncate(time.Microsecond)
		created = append(created, c)
		rid := seed(t, pool, `INSERT INTO remediations (incident_id, action, params, status, created_at) VALUES ($1, 'a', '{}', $2, $3) RETURNING id`, id, r.status, c)
		if r.check != nil {
			seed(t, pool, `INSERT INTO remediation_checks (remediation_id, incident_id, channel, thread_ts, target, due_at, status, verdict) VALUES ($1, $2, 'c', 't', '{}', $3, $4, $5) RETURNING id`,
				rid, id, r.check.due, r.check.status, r.check.verdict)
		}
	}
	return id, created
}

func feedback(t *testing.T, pool *pgxpool.Pool, id int64, outcome string, action *string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO incident_feedback (incident_id, outcome, action_taken, trigger_key) VALUES ($1, $2, $3, 'k')`, id, outcome, action); err != nil {
		t.Fatal(err)
	}
}

func TestProgressStages(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	m := time.Minute
	rec, unch, worse, inc := sp("recovered"), sp("unchanged"), sp("worse"), sp("inconclusive")
	due := at().Add(2 * time.Hour)
	succeeded := func(c *chk) rem { return rem{"succeeded", 5 * m, c} }
	parent, _ := seedProgress(t, pool, false, nil)
	cases := []struct {
		name     string
		resolved bool
		parent   *int64
		rems     []rem
		feedback [2]*string // outcome, action
		stage    string
		until    func(created []time.Time) *time.Time
	}{
		{name: "needs_you", rems: []rem{{"proposed", 5 * m, nil}}, stage: "needs_you",
			until: func(c []time.Time) *time.Time { u := c[0].Add(15 * m); return &u }},
		{name: "a proposal past its window", rems: []rem{{"proposed", 16 * m, nil}}, stage: "no_fix"},
		{name: "the last remediation decides", rems: []rem{{"failed", 40 * m, nil}, {"proposed", 2 * m, nil}}, stage: "needs_you",
			until: func(c []time.Time) *time.Time { u := c[1].Add(15 * m); return &u }},
		{name: "applying", rems: []rem{{"executing", m, nil}}, stage: "applying"},
		{name: "approved counts as applying", rems: []rem{{"approved", m, nil}}, stage: "applying"},
		{name: "checking", rems: []rem{succeeded(&chk{"pending", nil, due})}, stage: "checking",
			until: func([]time.Time) *time.Time { return &due }},
		{name: "checking, running", rems: []rem{succeeded(&chk{"running", nil, due})}, stage: "checking",
			until: func([]time.Time) *time.Time { return &due }},
		{name: "checking a pull request waits for its merge", rems: []rem{succeeded(&chk{"awaiting", nil, due})}, stage: "checking"},
		{name: "failed", rems: []rem{{"failed", 5 * m, nil}}, stage: "not_held"},
		{name: "unchanged", rems: []rem{succeeded(&chk{"done", unch, due})}, stage: "not_held"},
		{name: "worse", rems: []rem{succeeded(&chk{"done", worse, due})}, stage: "not_held"},
		{name: "held", rems: []rem{succeeded(&chk{"done", rec, due})}, stage: "held"},
		{name: "no remediation", stage: "no_fix"},
		{name: "rejected", rems: []rem{{"rejected", 5 * m, nil}}, stage: "no_fix"},
		{name: "succeeded, no check", rems: []rem{succeeded(nil)}, stage: "no_fix"},
		{name: "succeeded, check expired", rems: []rem{succeeded(&chk{"expired", nil, due})}, stage: "no_fix"},
		{name: "succeeded, check inconclusive", rems: []rem{succeeded(&chk{"done", inc, due})}, stage: "no_fix"},
		{name: "merged whatever else it has", parent: &parent, rems: []rem{{"proposed", m, nil}}, stage: "merged"},
		{name: "merged and resolved", resolved: true, parent: &parent, rems: []rem{succeeded(&chk{"done", rec, due})}, stage: "merged"},
		{name: "fixed by the agent", resolved: true, rems: []rem{succeeded(&chk{"done", rec, due})}, stage: "fixed_by_agent"},
		{name: "fixed by the agent, on an earlier remediation", resolved: true,
			rems: []rem{{"succeeded", 50 * m, &chk{"done", rec, due}}, {"failed", 5 * m, nil}}, stage: "fixed_by_agent"},
		{name: "fixed by a person", resolved: true, feedback: [2]*string{sp("resolved"), sp("restarted the pod")}, stage: "fixed_by_person"},
		{name: "after a fix nobody confirmed", resolved: true, rems: []rem{succeeded(&chk{"done", unch, due})}, stage: "after_fix"},
		{name: "after a fix, feedback names no action", resolved: true, rems: []rem{succeeded(nil)},
			feedback: [2]*string{sp("resolved"), sp(" ")}, stage: "after_fix"},
		{name: "cleared", resolved: true, stage: "cleared"},
		{name: "cleared, feedback says unresolved", resolved: true, feedback: [2]*string{sp("unresolved"), sp("restarted the pod")}, stage: "cleared"},
	}
	for _, tc := range cases {
		id, created := seedProgress(t, pool, tc.resolved, tc.parent, tc.rems...)
		if tc.feedback[0] != nil {
			feedback(t, pool, id, *tc.feedback[0], tc.feedback[1])
		}
		var want *time.Time
		if tc.until != nil {
			want = tc.until(created)
		}
		d, err := s.Detail(context.Background(), id)
		if err != nil || d == nil {
			t.Fatalf("%s: %v %v", tc.name, d, err)
		}
		p, err := s.List(context.Background(), Filter{Alertname: sp("orders-api")})
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(p.Rows, func(r Row) bool { return r.ID == id })
		if i < 0 {
			t.Fatalf("%s: not on the list", tc.name)
		}
		for where, got := range map[string]Progress{"detail": d.Progress, "list": p.Rows[i].Progress} {
			if got.Stage != tc.stage || (got.Until == nil) != (want == nil) || (want != nil && !got.Until.Equal(*want)) {
				t.Errorf("%s (%s): stage %q until %v, want %q %v", tc.name, where, got.Stage, got.Until, tc.stage, want)
			}
		}
	}
}

// state=needs_you is the stage, not a second reading of it: over the same rows both give the same incidents.
func TestNeedsYouFilterIsTheStage(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	m := time.Minute
	seedProgress(t, pool, false, nil, rem{"proposed", 5 * m, nil})
	seedProgress(t, pool, false, nil, rem{"proposed", 16 * m, nil})
	seedProgress(t, pool, false, nil, rem{"failed", 30 * m, nil}, rem{"proposed", m, nil})
	seedProgress(t, pool, false, nil, rem{"executing", m, nil})
	seedProgress(t, pool, true, nil, rem{"succeeded", 5 * m, nil})
	seedProgress(t, pool, false, nil)
	all, err := s.List(context.Background(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var want []int64
	for _, r := range all.Rows {
		if r.Progress.Stage == "needs_you" {
			want = append(want, r.ID)
		}
	}
	got, err := s.List(context.Background(), Filter{State: sp(StateNeedsYou)})
	if err != nil {
		t.Fatal(err)
	}
	if len(want) != 2 || !slices.Equal(ids(got), want) || got.Total != 2 {
		t.Errorf("needs_you: %v total %d, the stage says %v", ids(got), got.Total, want)
	}
}
