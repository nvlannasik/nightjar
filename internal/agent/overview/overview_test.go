package overview

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
)

var noon = time.Date(2026, 3, 9, 12, 30, 0, 0, time.UTC) // the day after a US DST change

func newStore(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	pool := dbtest.NewDB(t)
	if err := db.Migrate(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	s := New(pool)
	s.now = func() time.Time { return noon }
	return s, pool
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// inc adds an incident created ago before noon (its alert started at the same moment); resolvedAfter < 0 leaves it open.
func inc(t *testing.T, pool *pgxpool.Pool, alert string, ns, sev *string, ago, resolvedAfter time.Duration) {
	t.Helper()
	at := noon.Add(-ago)
	var res *time.Time
	if resolvedAfter >= 0 {
		r := at.Add(resolvedAfter)
		res = &r
	}
	exec(t, pool, `INSERT INTO incidents (alertname, namespace, severity, rca, created_at, resolved_at, alert_started_at) VALUES ($1,$2,$3,'r',$4,$5,$4)`,
		alert, ns, sev, at, res)
}

func sp(s string) *string { return &s }

func TestLoadEmpty(t *testing.T) {
	s, _ := newStore(t)
	for r, n := range map[Range]int{R24h: 25, R7d: 8, R30d: 31} {
		o, err := s.Load(context.Background(), r, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		if len(o.Series) != n || o.Total != 0 || o.MTTRMs != nil || o.Previous.MTTRMs != nil {
			t.Errorf("%s: %d buckets, total %d, mttr %v", r, len(o.Series), o.Total, o.MTTRMs)
		}
		for _, p := range o.Series {
			if p.Count != 0 {
				t.Errorf("%s: %v", r, p)
			}
		}
		if o.Severity == nil || o.Recurring == nil || o.Tokens.ByBackend == nil {
			t.Errorf("%s: a nil slice would marshal as null", r)
		}
	}
}

func TestLoadSeries(t *testing.T) {
	s, pool := newStore(t)
	inc(t, pool, "A", nil, nil, 3*24*time.Hour, -1)
	inc(t, pool, "A", nil, nil, 3*24*time.Hour+time.Minute, time.Minute)
	inc(t, pool, "B", nil, nil, time.Hour, -1)
	inc(t, pool, "C", nil, nil, 40*24*time.Hour, -1) // outside every window
	// a pool whose session zone is New York: the buckets must not move, nor the daily step across the DST change
	cfg := pool.Config()
	cfg.ConnConfig.RuntimeParams["timezone"] = "America/New_York"
	ny, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ny.Close()
	s.pool = ny
	o, err := s.Load(context.Background(), R30d, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	sum, nonzero := 0, 0
	for i, p := range o.Series {
		sum += p.Count
		if p.Count > 0 {
			nonzero++
		}
		if p.At.Location() != time.UTC || p.At.Hour() != 0 || p.At.Minute() != 0 {
			t.Errorf("bucket %d starts at %v", i, p.At)
		}
		if i > 0 && !p.At.Equal(o.Series[i-1].At.Add(24*time.Hour)) {
			t.Errorf("bucket %d is not a day after the one before: %v", i, p.At)
		}
	}
	if sum != o.Total || o.Total != 3 || nonzero != 2 {
		t.Errorf("sum %d total %d nonzero %d", sum, o.Total, nonzero)
	}
	if last := o.Series[len(o.Series)-1].At; !last.Equal(time.Date(2026, 3, 9, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("last bucket %v", last)
	}
	h, err := s.Load(context.Background(), R24h, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if at := h.Series[len(h.Series)-2]; h.Bucket != "hour" || at.At.Hour() != 11 || at.Count != 1 {
		t.Errorf("24h: %v", h.Series)
	}
}

func TestLoadPrevious(t *testing.T) {
	s, pool := newStore(t)
	day := 24 * time.Hour
	inc(t, pool, "A", nil, nil, 7*day, time.Hour)       // exactly on the boundary: the CURRENT window's oldest edge
	inc(t, pool, "B", nil, nil, 7*day+time.Second, -1)  // the previous window
	inc(t, pool, "C", nil, nil, 14*day, 3*time.Hour)    // exactly 2W: previous
	inc(t, pool, "D", nil, nil, 14*day+time.Second, -1) // before both
	exec(t, pool, `INSERT INTO incident_feedback (incident_id, trigger_key, created_at) VALUES (1,'a',$1),(1,'b',$2)`,
		noon.Add(-8*day), noon.Add(-day))
	o, err := s.Load(context.Background(), R7d, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if o.Total != 1 || o.Resolved != 1 || *o.MTTRMs != float64(time.Hour.Milliseconds()) {
		t.Errorf("current %d %d %v", o.Total, o.Resolved, o.MTTRMs)
	}
	p := o.Previous
	if p.Total != 2 || p.Open != 1 || p.FeedbackTotal != 1 || *p.MTTRMs != float64((3*time.Hour).Milliseconds()) {
		t.Errorf("previous %+v", p)
	}
	if o.Feedback.Total != 1 {
		t.Errorf("feedback %+v", o.Feedback)
	}
}

func TestLoadVerdicts(t *testing.T) {
	s, pool := newStore(t)
	inc(t, pool, "A", nil, nil, time.Hour, -1)
	for i, v := range []*string{sp("recovered"), sp("recovered"), sp("worse"), nil, nil, nil} {
		exec(t, pool, `INSERT INTO remediations (id, incident_id, action, params, status, created_at) VALUES ($1,1,'x','{}',$2,$3)`,
			i+1, []string{"succeeded", "failed", "succeeded", "failed", "proposed", "succeeded"}[i], noon.Add(-time.Hour))
		exec(t, pool, `INSERT INTO remediation_checks (remediation_id, channel, thread_ts, target, due_at, verdict, created_at)
		               VALUES ($1,'c','t','{}',$2,$3,$2)`, i+1, noon.Add(-time.Hour), v)
	}
	// a PR nobody merged: its check expired with no verdict, and is not "still being checked"
	exec(t, pool, `INSERT INTO remediations (id, incident_id, action, params, status, created_at) VALUES (7,1,'x','{}','succeeded',$1)`, noon.Add(-time.Hour))
	exec(t, pool, `INSERT INTO remediation_checks (remediation_id, channel, thread_ts, target, due_at, status, created_at)
	               VALUES (7,'c','t','{}',$1,'expired',$1)`, noon.Add(-time.Hour))
	exec(t, pool, `UPDATE remediation_checks SET status = 'awaiting' WHERE remediation_id = 4`)
	exec(t, pool, `UPDATE remediation_checks SET status = 'running' WHERE remediation_id = 5`) // being read right now, under a lease
	o, err := s.Load(context.Background(), R7d, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if v := o.Verdicts; v.Recovered != 2 || v.Worse != 1 || v.Pending != 3 || v.Unchanged != 0 || v.Inconclusive != 0 {
		t.Errorf("verdicts %+v", v)
	}
	if o.Remediations.Succeeded != 4 || o.Remediations.Failed != 2 {
		t.Errorf("remediations %+v", o.Remediations)
	}
}

func TestLoadUsage(t *testing.T) {
	s, pool := newStore(t)
	for i := range 22 {
		exec(t, pool, `INSERT INTO llm_usage (backend, model, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, created_at)
		               VALUES ($1,$2,$3,2,3,4,$4)`, fmt.Sprintf("b%02d", i), "m", 10+i, noon.Add(-time.Hour))
	}
	exec(t, pool, `INSERT INTO llm_usage (input_tokens, created_at) VALUES (1, $1)`, noon.Add(-time.Hour))
	o, err := s.Load(context.Background(), R24h, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	tk := o.Tokens
	if len(tk.ByBackend) != 20 || tk.Calls != 23 || tk.Output != 44 || tk.CacheRead != 66 || tk.CacheCreation != 88 {
		t.Errorf("%d lines, %+v", len(tk.ByBackend), tk)
	}
	if want := int64(22*10 + 21*22/2 + 1); tk.Input != want {
		t.Errorf("input %d, want %d", tk.Input, want)
	}
	if tk.ByBackend[0].Backend != "b21" {
		t.Errorf("largest first: %+v", tk.ByBackend[0])
	}
	// the NULL backend is the smallest line, so it is cut from 20; look at it with room
	exec(t, pool, `DELETE FROM llm_usage WHERE backend IN ('b00','b01','b02')`)
	if o, err = s.Load(context.Background(), R24h, time.UTC); err != nil {
		t.Fatal(err)
	}
	last := o.Tokens.ByBackend[len(o.Tokens.ByBackend)-1]
	if last.Backend != "unknown" || last.Model != "unknown" {
		t.Errorf("NULL backend: %+v", last)
	}
}

func TestLoadRecurring(t *testing.T) {
	s, pool := newStore(t)
	for i := range 12 {
		for range i + 1 {
			inc(t, pool, fmt.Sprintf("A%02d", i), sp("n"), sp("critical"), time.Hour, -1)
		}
	}
	inc(t, pool, "A11", nil, nil, time.Hour, -1) // the same alert with no namespace is its own row
	o, err := s.Load(context.Background(), R7d, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Recurring) != 10 || o.Recurring[0].Alertname != "A11" || o.Recurring[0].Count != 12 || *o.Recurring[0].Namespace != "n" {
		t.Fatalf("%+v", o.Recurring)
	}
	if o.Recurring[9].Alertname != "A02" || o.Severity[0].Severity != "critical" {
		t.Errorf("%+v %+v", o.Recurring[9], o.Severity)
	}
	if last := o.Severity[len(o.Severity)-1]; last.Severity != "unknown" || last.Count != 1 {
		t.Errorf("a NULL severity is unknown: %+v", o.Severity)
	}
	exec(t, pool, `DELETE FROM incidents WHERE namespace IS NOT NULL AND alertname <> 'A11'`)
	if o, err = s.Load(context.Background(), R7d, time.UTC); err != nil {
		t.Fatal(err)
	}
	if len(o.Recurring) != 2 || o.Recurring[1].Namespace != nil {
		t.Errorf("the NULL namespace stays apart: %+v", o.Recurring)
	}
}

// MTTR runs from the alert's own start, over the rows that have both ends; a row with no recorded start is left out.
func TestLoadMTTRFromAlertStart(t *testing.T) {
	s, pool := newStore(t)
	inc(t, pool, "A", nil, nil, 5*time.Hour, time.Hour) // created 5h ago, resolved 1h after: 4h before noon
	exec(t, pool, `UPDATE incidents SET alert_started_at = created_at - interval '2 hours'`)
	inc(t, pool, "B", nil, nil, 4*time.Hour, 10*time.Minute) // no recorded start: not in the mean
	exec(t, pool, `UPDATE incidents SET alert_started_at = NULL WHERE alertname = 'B'`)
	o, err := s.Load(context.Background(), R24h, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if o.Total != 2 || o.Resolved != 2 || o.MTTRMs == nil || *o.MTTRMs != float64((3*time.Hour).Milliseconds()) {
		t.Errorf("current %d %d %v", o.Total, o.Resolved, o.MTTRMs)
	}
	exec(t, pool, `UPDATE incidents SET alert_started_at = NULL`)
	if o, err = s.Load(context.Background(), R24h, time.UTC); err != nil || o.MTTRMs != nil {
		t.Errorf("no recorded start gives null: %v %v", o.MTTRMs, err)
	}
}

func TestLoadPreviousMTTRFromAlertStart(t *testing.T) {
	s, pool := newStore(t)
	day := 24 * time.Hour
	inc(t, pool, "C", nil, nil, 8*day, time.Hour)
	exec(t, pool, `UPDATE incidents SET alert_started_at = created_at - interval '1 hour'`)
	inc(t, pool, "D", nil, nil, 9*day, time.Minute) // no start: left out
	exec(t, pool, `UPDATE incidents SET alert_started_at = NULL WHERE alertname = 'D'`)
	o, err := s.Load(context.Background(), R7d, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if o.Previous.Total != 2 || o.Previous.MTTRMs == nil || *o.Previous.MTTRMs != float64((2*time.Hour).Milliseconds()) {
		t.Errorf("previous %+v", o.Previous)
	}
}

// A resolved time before the alert's start (clock skew, a corrected row) is no duration: the row is left out of the
// mean, like one with no start, in both windows.
func TestLoadMTTRLeavesOutAResolveBeforeTheStart(t *testing.T) {
	s, pool := newStore(t)
	day := 24 * time.Hour
	for _, ago := range []time.Duration{5 * time.Hour, 8 * day} {
		inc(t, pool, "ok", nil, nil, ago, time.Hour)
		inc(t, pool, "skew", nil, nil, ago, time.Hour)
	}
	exec(t, pool, `UPDATE incidents SET alert_started_at = resolved_at + interval '3 hours' WHERE alertname = 'skew'`)
	o, err := s.Load(context.Background(), R7d, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if o.MTTRMs == nil || *o.MTTRMs != float64(time.Hour.Milliseconds()) || o.Previous.MTTRMs == nil || *o.Previous.MTTRMs != float64(time.Hour.Milliseconds()) {
		t.Errorf("current %v previous %v", o.MTTRMs, o.Previous.MTTRMs)
	}
}
