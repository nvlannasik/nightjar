package incidents

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

var keyT0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// seedKeyInc is one incident with a namespace of the caller's choosing (nil is NULL) and a parent.
func seedKeyInc(t *testing.T, pool *pgxpool.Pool, alert string, ns *string, at time.Time, parent *int64, rca string) int64 {
	t.Helper()
	return seed(t, pool, `INSERT INTO incidents (alertname, namespace, rca, created_at, parent_id, root_cause, severity)
		VALUES ($1, $2, $3, $4, $5, 'cause '||$1, 'warning') RETURNING id`, alert, ns, rca, at, parent)
}

func seedFeedback(t *testing.T, pool *pgxpool.Pool, incident int64, user string, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO incident_feedback (incident_id, slack_user, confirmed_root_cause, action_taken, outcome, created_at, trigger_key)
		 VALUES ($1, $2, 'bad config', 'rolled back', 'resolved', $3, $4)`, incident, user, at, at.String()); err != nil {
		t.Fatal(err)
	}
}

func seedRem(t *testing.T, pool *pgxpool.Pool, incident int64, status, verdict string, at time.Time) {
	t.Helper()
	var rid int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO remediations (incident_id, action, params, status, created_at) VALUES ($1, 'a', '{"summary":"restart it"}', $2, $3) RETURNING id`,
		incident, status, at).Scan(&rid); err != nil {
		t.Fatal(err)
	}
	if verdict == "" {
		return
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO remediation_checks (remediation_id, incident_id, channel, thread_ts, target, due_at, verdict)
		 VALUES ($1, $2, 'c', 't', '{}', now(), $3)`, rid, incident, verdict); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryKeysGroupByAlertAndNamespace(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	apps := sp("apps")
	parent := seedKeyInc(t, pool, "Crash", apps, keyT0, nil, "rca")
	seedKeyInc(t, pool, "Crash", apps, keyT0.Add(time.Hour), nil, "rca")
	// a child of a correlated incident, and one merged before it was linked, are not memory of their own
	seedKeyInc(t, pool, "Crash", apps, keyT0.Add(2*time.Hour), &parent, "Merged into #1")
	seedKeyInc(t, pool, "Crash", apps, keyT0.Add(3*time.Hour), nil, "Merged into #1")
	nullInc := seedKeyInc(t, pool, "Crash", nil, keyT0.Add(4*time.Hour), nil, "rca") // the NULL-namespace key is its own row
	seedFeedback(t, pool, nullInc, "U1", keyT0)
	pg, err := s.MemoryKeys(context.Background(), KeyFilter{Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	if pg.Total != 2 || len(pg.Rows) != 2 || pg.HasMore {
		t.Fatalf("page: %+v", pg)
	}
	var null, ns KeyRow
	for _, r := range pg.Rows {
		if r.Namespace == nil {
			null = r
		} else {
			ns = r
		}
	}
	if null.RCAs != 1 || null.Learned != 1 || ns.Learned != 0 || ns.RCAs != 2 || !ns.LastSeen.Equal(keyT0.Add(time.Hour)) {
		t.Errorf("null %+v, apps %+v", null, ns)
	}
}

func TestMemoryKeysCountsRanRemediationsAndOrdersLearnedFirst(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	a := seedKeyInc(t, pool, "Old", sp("x"), keyT0, nil, "rca")
	b := seedKeyInc(t, pool, "New", sp("x"), keyT0.Add(time.Hour), nil, "rca")
	seedFeedback(t, pool, a, "U1", keyT0)
	seedRem(t, pool, b, "succeeded", "recovered", keyT0)
	seedRem(t, pool, b, "failed", "worse", keyT0.Add(time.Minute))
	seedRem(t, pool, b, "proposed", "", keyT0.Add(2*time.Minute)) // not memory until it ran
	pg, err := s.MemoryKeys(context.Background(), KeyFilter{Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Rows) != 2 || pg.Rows[0].Alertname != "Old" || pg.Rows[0].Learned != 1 {
		t.Fatalf("learned first: %+v", pg.Rows)
	}
	n := pg.Rows[1]
	if n.Remediations != 2 || n.Recovered != 1 || n.Worse != 1 || n.Learned != 0 {
		t.Errorf("New: %+v", n)
	}
}

func TestMemoryKeysFilterAndPaging(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	for i := range 12 {
		seedKeyInc(t, pool, "Alert"+string(rune('A'+i)), sp("ns"), keyT0.Add(time.Duration(i)*time.Minute), nil, "rca")
	}
	p1, _ := s.MemoryKeys(context.Background(), KeyFilter{Page: 1})
	p2, _ := s.MemoryKeys(context.Background(), KeyFilter{Page: 2})
	p9, err := s.MemoryKeys(context.Background(), KeyFilter{Page: 9})
	if err != nil {
		t.Fatal(err)
	}
	if len(p1.Rows) != PageSize || !p1.HasMore || p1.Total != 12 || len(p2.Rows) != 2 || p2.HasMore {
		t.Errorf("p1 %d/%v/%d p2 %d/%v", len(p1.Rows), p1.HasMore, p1.Total, len(p2.Rows), p2.HasMore)
	}
	if p9.Total != 12 || len(p9.Rows) != 0 || p9.HasMore { // a page past the end still reports the true total
		t.Errorf("past the end: %+v", p9)
	}
	if p1.Rows[0].Alertname != "AlertL" {
		t.Errorf("newest first among equals: %s", p1.Rows[0].Alertname)
	}
	f, _ := s.MemoryKeys(context.Background(), KeyFilter{Page: 1, Alertname: sp("AlertB"), Namespace: sp("ns")})
	if f.Total != 1 || f.Rows[0].Alertname != "AlertB" {
		t.Errorf("filter: %+v", f)
	}
	none, _ := s.MemoryKeys(context.Background(), KeyFilter{Page: 1, Namespace: sp("other")})
	if none.Total != 0 || none.Rows == nil {
		t.Errorf("no match: %+v", none)
	}
}

func TestMemoryKeyDetailIsOneKeyExactlyNullIncluded(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	apps := seedKeyInc(t, pool, "Crash", sp("apps"), keyT0, nil, "rca")
	null := seedKeyInc(t, pool, "Crash", nil, keyT0.Add(time.Hour), nil, "rca")
	seedKeyInc(t, pool, "Crash", nil, keyT0.Add(2*time.Hour), &null, "Merged into #2")
	seedFeedback(t, pool, null, "U9", keyT0)
	seedFeedback(t, pool, apps, "U8", keyT0)
	seedRem(t, pool, null, "failed", "unchanged", keyT0)
	seedRem(t, pool, null, "proposed", "", keyT0.Add(time.Minute))
	d, err := s.MemoryKey(context.Background(), "Crash", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.RCAs) != 1 || d.RCAs[0].IncidentID != null || len(d.Learned) != 1 || d.Learned[0].IncidentID != null || *d.Learned[0].SlackUser != "U9" {
		t.Errorf("NULL key: %+v", d)
	}
	if len(d.Remediations) != 1 || d.Remediations[0].Summary != "restart it" || *d.Remediations[0].Verdict != "unchanged" || d.Remediations[0].Status != "failed" {
		t.Errorf("remediations: %+v", d.Remediations)
	}
	a, _ := s.MemoryKey(context.Background(), "Crash", sp("apps"))
	if len(a.RCAs) != 1 || a.RCAs[0].IncidentID != apps || len(a.Remediations) != 0 {
		t.Errorf("apps key: %+v", a)
	}
	none, _ := s.MemoryKey(context.Background(), "Nope", nil)
	if none.Learned == nil || none.RCAs == nil || none.Remediations == nil {
		t.Errorf("empty key must be empty slices: %+v", none)
	}
}

func TestMemoryKeyDetailIsNewestFirstAndCappedAt20(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	var last int64
	for i := range 25 {
		last = seedKeyInc(t, pool, "Many", sp("n"), keyT0.Add(time.Duration(i)*time.Minute), nil, "rca")
	}
	d, _ := s.MemoryKey(context.Background(), "Many", sp("n"))
	if len(d.RCAs) != 20 || d.RCAs[0].IncidentID != last {
		t.Errorf("rcas: %d, first %d", len(d.RCAs), d.RCAs[0].IncidentID)
	}
}

func TestThreadIncidentsGivesTheFirstOfAThread(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	mk := func(alert, thread string, at time.Time, parent *int64, rca string, resolved bool) int64 {
		return seed(t, pool, `INSERT INTO incidents (alertname, rca, created_at, thread_ts, channel, parent_id, severity, resolved_at)
			VALUES ($1, $2, $3, $4, 'C1', $5, 'critical', CASE WHEN $6 THEN $3::timestamptz END) RETURNING id`, alert, rca, at, thread, parent, resolved)
	}
	first := mk("First", "100.1", keyT0, nil, "rca", true)
	mk("Second", "100.1", keyT0.Add(time.Hour), nil, "rca", false)
	mk("Child", "100.1", keyT0.Add(-time.Hour), &first, "Merged into #1", false) // older, but not top level
	mk("Other", "200.2", keyT0, nil, "rca", false)
	m, err := s.ThreadIncidents(context.Background(), []string{"100.1", "300.3"})
	if err != nil {
		t.Fatal(err)
	}
	got := m["100.1"]
	if len(m) != 1 || got.ID != first || got.Alertname != "First" || !got.Resolved || *got.Severity != "critical" {
		t.Errorf("%+v", m)
	}
	if e, err := s.ThreadIncidents(context.Background(), nil); err != nil || len(e) != 0 {
		t.Errorf("empty: %v %v", e, err)
	}
}

// A thread names its incident as the list does: by the headline when there is one.
func TestThreadIncidentsSayTheHeadline(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	seed(t, pool, `INSERT INTO incidents (alertname, rca, thread_ts, channel, headline) VALUES ('PodOOM', 'r', '100.1', 'C1', 'orders-api keeps getting killed') RETURNING id`)
	seed(t, pool, `INSERT INTO incidents (alertname, rca, thread_ts, channel) VALUES ('Other', 'r', '200.2', 'C1') RETURNING id`)
	m, err := s.ThreadIncidents(context.Background(), []string{"100.1", "200.2"})
	if err != nil {
		t.Fatal(err)
	}
	if h := m["100.1"].Headline; h == nil || *h != "orders-api keeps getting killed" || m["200.2"].Headline != nil {
		t.Errorf("%+v", m)
	}
}

// A question from the dashboard is answered in the channel the incident was posted in. A merged alert counts: its
// row has the thread too, and a thread with a top-level row says that row's channel first.
func TestThreadChannelIsTheChannelOfAnyRowOfTheThread(t *testing.T) {
	pool := newDB(t)
	s := New(pool, cluster0)
	mk := func(thread, channel, rca string, at time.Time, parent *int64) int64 {
		return seed(t, pool, `INSERT INTO incidents (alertname, rca, created_at, thread_ts, channel, parent_id)
			VALUES ('A', $1, $2, $3, $4, $5) RETURNING id`, rca, at, thread, channel, parent)
	}
	top := mk("100.1", "C-top", "rca", keyT0, nil)
	mk("100.1", "C-child", "Merged into #1", keyT0.Add(-time.Hour), &top)
	mk("400.4", "C-merged", "Merged into #9", keyT0, nil) // a merged alert whose parent was never linked
	mk("500.5", "", "rca", keyT0, nil)                    // no channel stored: not an answer
	for thread, want := range map[string]string{"100.1": "C-top", "400.4": "C-merged", "500.5": "", "600.6": ""} {
		got, err := s.ThreadChannel(context.Background(), thread)
		if err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", thread, got, err, want)
		}
	}
}
