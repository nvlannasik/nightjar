package digest

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

func newDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := dbtest.NewDB(t)
	if err := db.Migrate(context.Background(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return pool
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestNilPoolStoreIsInert(t *testing.T) {
	s, ctx := NewStore(nil), context.Background()
	if s.Enabled() {
		t.Error("no pool, not enabled")
	}
	if won, err := s.Claim(ctx, "2026-11-21", "C"); won || err != nil {
		t.Error("a nil pool never wins a day")
	}
	if c, err := s.IncidentCounts(ctx, 24, 1); c != nil || err != nil {
		t.Error("counts are unread")
	}
	if n, err := s.OpenTotal(ctx); n != nil || err != nil {
		t.Error("open total is unread")
	}
	if err := s.Posted(ctx, "2026-11-21", "1", "x"); err != nil {
		t.Error(err)
	}
}

func TestClaimIsOnePerDayEvenConcurrently(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.Claim(ctx, "2026-11-21", "C1")
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if ok {
				wins++
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d winners", wins)
	}
	if ok, _ := s.Claim(ctx, "2026-11-22", "C1"); !ok {
		t.Error("the next day is a new claim")
	}
	if err := s.Posted(ctx, "2026-11-21", "171.1", "the text"); err != nil {
		t.Fatal(err)
	}
	var ch, ts, text string
	if err := pool.QueryRow(ctx, `SELECT channel, ts, text FROM daily_digests WHERE day = '2026-11-21'`).Scan(&ch, &ts, &text); err != nil {
		t.Fatal(err)
	}
	if ch != "C1" || ts != "171.1" || text != "the text" {
		t.Errorf("%s %s %s", ch, ts, text)
	}
}

func TestIncidentCountsAndOpenTotal(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	ins := `INSERT INTO incidents (id, alertname, namespace, cluster, rca, parent_id, created_at, alert_started_at, resolved_at)
	        VALUES ($1, $2, $3, $4, 'r', NULL, now() - make_interval(hours => $5), now() - make_interval(hours => $5), CASE WHEN $6 THEN now() - make_interval(hours => $5) + interval '10 minutes' END)`
	exec(t, pool, ins, 1, "A", "ns", "dev", 2, true)  // resolved in 10 min
	exec(t, pool, ins, 2, "A", "ns", "dev", 3, false) // open
	exec(t, pool, ins, 4, "A", "ns", "dev", 72, true) // resolved in 10 min, and fixed
	exec(t, pool, ins, 5, "C", nil, nil, 960, false)  // open, old: in the total only
	exec(t, pool, `INSERT INTO incidents (id, alertname, rca, parent_id, created_at) VALUES (3, 'A', 'Merged into #1', 1, now())`)
	exec(t, pool, `INSERT INTO remediations (incident_id, action, params, status) VALUES (4, 'k8s_scale', '{}', 'succeeded'), (4, 'k8s_scale', '{}', 'succeeded'), (1, 'k8s_scale', '{}', 'failed')`)
	s := NewStore(pool)

	day, err := s.IncidentCounts(ctx, 24, 1)
	if err != nil || len(day) != 1 {
		t.Fatalf("24 h: %+v %v", day, err)
	}
	g := day[0]
	if g.Alertname != "A" || g.Count != 2 || g.Open != 1 || g.Resolved != 1 || g.Quick != 1 || g.Acted != 0 || g.MedianMinutes == nil || *g.MedianMinutes != 10 ||
		g.Namespace == nil || *g.Namespace != "ns" || g.Cluster == nil || *g.Cluster != "dev" {
		t.Errorf("24 h row %+v", g)
	}
	week, err := s.IncidentCounts(ctx, 168, 3)
	if err != nil || len(week) != 1 || week[0].Count != 3 || week[0].Resolved != 2 || week[0].Quick != 2 || week[0].Acted != 1 {
		t.Errorf("7 d: %+v %v", week, err)
	}
	if none, _ := s.IncidentCounts(ctx, 168, 4); len(none) != 0 || none == nil {
		t.Errorf("minCount keeps only the repeaters: %+v", none)
	}
	if n, err := s.OpenTotal(ctx); err != nil || n == nil || *n != 2 {
		t.Errorf("open total %v %v (the merged child is not counted)", n, err)
	}
}

// The brief's review focus 5: the digest at DIGEST_TIME in DIGEST_TIMEZONE with several replicas and
// restarts posts once per day, never after the 3 h window, and never again after a failed post.
func TestDigestPostsOncePerDay(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	store, slack := NewStore(pool), &slackx.Fake{}
	replica := func() *Scheduler { return sched(store, slack) }
	both := func(a, b *Scheduler, now string) (Outcome, Outcome) {
		var oa, ob Outcome
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); oa, _ = a.RunIfDue(ctx, at(now)) }()
		go func() { defer wg.Done(); ob, _ = b.RunIfDue(ctx, at(now)) }()
		wg.Wait()
		return oa, ob
	}
	sent := func() int {
		n := 0
		for _, c := range slack.Of(slackx.MethodPost) {
			if c.Err == nil {
				n++
			}
		}
		return n
	}
	a, b := replica(), replica()

	// day 1: two replicas at the same instant: one posts
	oa, ob := both(a, b, "2026-11-21T01:00:00Z")
	if !(oa == Posted && ob == Lost || oa == Lost && ob == Posted) || sent() != 1 {
		t.Fatalf("day 1: %s %s, %d sent", oa, ob, sent())
	}
	if oa, ob = both(a, b, "2026-11-21T01:05:00Z"); oa != Settled || ob != Settled {
		t.Errorf("settled: %s %s", oa, ob)
	}
	// a restart inside the window: a fresh replica asks the DB and loses
	if got, _ := replica().RunIfDue(ctx, at("2026-11-21T02:30:00Z")); got != Lost || sent() != 1 {
		t.Errorf("restart: %s, %d sent", got, sent())
	}
	// never after the window (11:00 Jakarta)
	if got, _ := replica().RunIfDue(ctx, at("2026-11-21T04:00:00Z")); got != NotDue {
		t.Errorf("after the window: %s", got)
	}
	var ts, text *string
	if err := pool.QueryRow(ctx, `SELECT ts, text FROM daily_digests WHERE day = '2026-11-21'`).Scan(&ts, &text); err != nil || ts == nil || text == nil {
		t.Fatalf("day 1 row: %v %v %v", ts, text, err)
	}

	// day 2: the post fails after the claim: skipped, never retried, by anyone
	slack.FailNext(slackx.MethodPost, "channel_not_found", 1)
	oa, ob = both(a, b, "2026-11-22T01:00:00Z")
	if !(oa == Failed && ob == Lost || oa == Lost && ob == Failed) || sent() != 1 {
		t.Fatalf("day 2: %s %s, %d sent", oa, ob, sent())
	}
	for _, now := range []string{"2026-11-22T01:05:00Z", "2026-11-22T02:00:00Z"} {
		if got, _ := replica().RunIfDue(ctx, at(now)); got != Lost {
			t.Errorf("%s: %s", now, got)
		}
	}
	if sent() != 1 || len(slack.Of(slackx.MethodPost)) != 2 {
		t.Errorf("a failed post is not retried: %d sent, %d attempts", sent(), len(slack.Of(slackx.MethodPost)))
	}
	if err := pool.QueryRow(ctx, `SELECT ts, text FROM daily_digests WHERE day = '2026-11-22'`).Scan(&ts, &text); err != nil || ts != nil || text != nil {
		t.Errorf("day 2 row is claimed with no ts: %v %v %v", ts, text, err)
	}

	// day 3 is a new claim
	if oa, ob = both(a, b, "2026-11-23T01:00:00Z"); sent() != 2 || !(oa == Posted || ob == Posted) {
		t.Errorf("day 3: %s %s, %d sent", oa, ob, sent())
	}
}

func TestArchiveIsPostedDaysNewestFirst(t *testing.T) {
	pool, ctx := newDB(t), context.Background()
	s := NewStore(pool)
	if got, err := s.Archive(ctx); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	if got, err := NewStore(nil).Archive(ctx); err != nil || got == nil {
		t.Fatalf("nil pool: %v %v", got, err)
	}
	for _, d := range []string{"2026-12-01", "2026-12-02", "2026-12-03"} {
		if ok, err := s.Claim(ctx, d, "C"); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	// the 2nd was claimed but its post failed: no text
	exec(t, pool, `UPDATE daily_digests SET text = 'one' WHERE day = '2026-12-01'`)
	exec(t, pool, `UPDATE daily_digests SET text = 'three' WHERE day = '2026-12-03'`)
	got, err := s.Archive(ctx)
	if err != nil || len(got) != 2 || got[0].Day != "2026-12-03" || got[0].Text != "three" || got[1].Day != "2026-12-01" || got[0].PostedAt.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	exec(t, pool, `INSERT INTO daily_digests (day, channel, text) SELECT date '2026-01-01' + g, 'C', 'x' FROM generate_series(1,40) g`)
	if got, err = s.Archive(ctx); err != nil || len(got) != 30 {
		t.Fatalf("%d %v", len(got), err)
	}
}
