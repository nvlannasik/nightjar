package trace

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// put writes one event `age` ago; name and outcome may be "" for NULL.
func put(t *testing.T, pool *pgxpool.Pool, thread, kind, name, outcome, payload string, age time.Duration) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO agent_events (thread_ts, seq, kind, name, outcome, payload, created_at)
		 VALUES ($1, 0, $2, NULLIF($3, ''), NULLIF($4, ''), $5::jsonb, now() - make_interval(secs => $6))`,
		thread, kind, name, outcome, payload, age.Seconds()); err != nil {
		t.Fatal(err)
	}
}

const day = 24 * time.Hour

func TestHarnessCountsProductionInvestigationsOnly(t *testing.T) {
	pool := newDB(t)
	start := func(thread, payload string, age time.Duration) { put(t, pool, thread, "start", "", "", payload, age) }
	start("1.1", `{"source":"prod","phase":"investigate","run":"a"}`, day)
	start("2.1", `{"source":"prod","phase":"investigate","run":"b"}`, 10*day) // 30 days only
	start("3.1", `{"source":"prod","phase":"investigate","run":"c"}`, 31*day) // out
	start("4.1", `{"source":"bench","phase":"investigate","run":"d"}`, day)   // a benchmark run
	start("5.1", `{"source":"prod","phase":"propose","run":"e"}`, day)        // the proposal run belongs to the investigation
	start("1.1/sub-1", `{"source":"prod","phase":"investigate","run":"f"}`, day)
	h, err := NewStore(pool).Harness(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if h.Runs7 != 1 || h.Runs30 != 2 {
		t.Errorf("7d %d, 30d %d; want 1 and 2", h.Runs7, h.Runs30)
	}
	if h.Gates == nil || h.LLM == nil {
		t.Error("an empty list is [], never null")
	}
}

func TestHarnessGatesByNameAndOutcome(t *testing.T) {
	pool := newDB(t)
	gate := func(name, outcome, payload string, age time.Duration) {
		put(t, pool, "1.1", "gate", name, outcome, payload, age)
	}
	gate("log-gap", "fired", `{"source":"prod"}`, day)
	gate("log-gap", "fired", `{"source":"prod"}`, 9*day)
	gate("log-gap", "nudge-accepted", `{"source":"prod"}`, day) // a nudge's resolution is an outcome of its own
	gate("log-gap", "fired", `{"source":"bench"}`, day)
	gate("log-gap", "fired", `{"source":"prod"}`, 40*day)
	gate("deadline", "fired", `{"source":"prod"}`, day)
	h, err := NewStore(pool).Harness(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []GateRow{{"log-gap", "fired", 1, 2}, {"deadline", "fired", 1, 1}, {"log-gap", "nudge-accepted", 1, 1}}
	if len(h.Gates) != 3 || h.Gates[0] != want[0] {
		t.Fatalf("%+v", h.Gates)
	}
	for _, w := range want {
		found := false
		for _, g := range h.Gates {
			found = found || g == w
		}
		if !found {
			t.Errorf("missing %+v in %+v", w, h.Gates)
		}
	}
}

func TestHarnessLLMLatencyJoinsProductionRunsByStoredColumns(t *testing.T) {
	pool := newDB(t)
	put(t, pool, "1.1", "start", "", "", `{"source":"prod","phase":"investigate","run":"prod-run"}`, day)
	put(t, pool, "2.1", "start", "", "", `{"source":"bench","phase":"investigate","run":"bench-run"}`, day)
	llm := func(name, run, ms string, age time.Duration) {
		put(t, pool, "1.1", "llm", name, "ok", `{"run":"`+run+`","ms":`+ms+`}`, age)
	}
	for _, ms := range []string{"100", "200", "300", "400"} {
		llm("glm", "prod-run", ms, day)
	}
	llm("glm", "bench-run", "9000", day)  // a bench run's call is not production latency
	llm("glm", "prod-run", `"slow"`, day) // not a number: no ms
	llm("glm", "prod-run", "5000", 8*day) // older than a week
	llm("", "prod-run", "50", day)        // no backend name
	put(t, pool, "1.1", "llm", "glm", "ok", `{"run":"prod-run"}`, day)
	h, err := NewStore(pool).Harness(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(h.LLM) != 2 {
		t.Fatalf("%+v", h.LLM)
	}
	if g := h.LLM[0]; g.Backend != "glm" || g.Calls != 4 || g.P50 != 250 || g.P95 != 385 {
		t.Errorf("%+v", g)
	}
	if g := h.LLM[1]; g.Backend != "(unknown)" || g.Calls != 1 || g.P50 != 50 {
		t.Errorf("%+v", g)
	}
}

// A start payload is ~20 KB a row: reading source, phase, run or ms out of one cost 1.4 s on 2026-11-30.
func TestHarnessStatementsNeverOpenAPayload(t *testing.T) {
	for name, q := range map[string]string{"runs": runsSQL, "gates": gatesSQL, "llm": llmSQL, "daily": dailySQL} {
		if strings.Contains(q, "payload") {
			t.Errorf("%s reads a payload", name)
		}
	}
}

func TestGateDailyHasThirtyUTCDaysWithZeros(t *testing.T) {
	pool := newDB(t)
	put(t, pool, "1.1", "gate", "log-gap", "fired", `{"source":"prod"}`, time.Hour)
	put(t, pool, "1.1", "gate", "log-gap", "fired", `{"source":"prod"}`, 2*time.Hour) // not necessarily the same day
	put(t, pool, "1.1", "gate", "log-gap", "fired", `{"source":"bench"}`, time.Hour)
	put(t, pool, "1.1", "gate", "deadline", "fired", `{"source":"prod"}`, time.Hour)
	put(t, pool, "1.1", "gate", "log-gap", "fired", `{"source":"prod"}`, 31*day) // outside the 30 days
	ctx := context.Background()
	// the statement reads days by UTC whatever the session says: one of these two zones is on another date than UTC at any hour
	for _, zone := range []string{"Pacific/Kiritimati", "Pacific/Pago_Pago"} {
		cfg := pool.Config()
		cfg.ConnConfig.RuntimeParams["timezone"] = zone
		zoned, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(zoned.Close)
		g, err := NewStore(zoned).Gate(ctx, "log-gap")
		if err != nil {
			t.Fatal(err)
		}
		if len(g.Daily) != 30 {
			t.Fatalf("%s: %d days", zone, len(g.Daily))
		}
		now := time.Now().UTC()
		if g.Daily[29].Day != now.Format("2006-01-02") || g.Daily[0].Day != now.AddDate(0, 0, -29).Format("2006-01-02") {
			t.Errorf("%s: days run %s to %s, now is %s UTC", zone, g.Daily[0].Day, g.Daily[29].Day, now.Format(time.RFC3339))
		}
		total := 0
		for _, d := range g.Daily {
			total += d.Count
		}
		today, yesterday := g.Daily[29].Count, g.Daily[28].Count
		if total != 2 || today+yesterday != 2 {
			t.Errorf("%s: %+v", zone, g.Daily)
		}
	}
}

func TestGateEventsNameTheTopLevelIncidentNeverAMergedChild(t *testing.T) {
	pool := newDB(t)
	ctx := context.Background()
	var parent, merged, child int64
	row := func(q string, args ...any) int64 {
		var id int64
		if err := pool.QueryRow(ctx, q, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	parent = row(`INSERT INTO incidents (alertname, rca, thread_ts) VALUES ('A', 'r', '1.1') RETURNING id`)
	merged = row(`INSERT INTO incidents (alertname, rca, thread_ts) VALUES ('B', 'Merged into #1', '1.1') RETURNING id`)
	child = row(`INSERT INTO incidents (alertname, rca, thread_ts, parent_id) VALUES ('C', 'r', '1.1', $1) RETURNING id`, parent)
	if merged <= parent || child <= merged {
		t.Fatal("the children are the newest rows")
	}
	put(t, pool, "1.1", "gate", "log-gap", "fired", `{"source":"prod","detail":"no log lines"}`, 2*time.Hour)
	put(t, pool, "1.1/sub-1", "gate", "log-gap", "fired", `{"source":"prod"}`, time.Hour) // a delegate names its parent's incident
	put(t, pool, "9.9", "gate", "log-gap", "fired", `{"source":"prod"}`, time.Hour)       // a thread with no incident
	put(t, pool, "9.9", "gate", "log-gap", "fired", `{"source":"bench"}`, time.Hour)
	g, err := NewStore(pool).Gate(ctx, "log-gap")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Events) != 3 {
		t.Fatalf("%+v", g.Events)
	}
	for _, e := range g.Events { // newest first
		switch e.ThreadTs {
		case "9.9":
			if e.IncidentID != nil {
				t.Errorf("a thread with no incident: %v", *e.IncidentID)
			}
		default:
			if e.IncidentID == nil || *e.IncidentID != parent {
				t.Errorf("%s names %v, want the top-level %d", e.ThreadTs, e.IncidentID, parent)
			}
		}
	}
	if g.Events[2].Detail != "no log lines" || g.Events[0].Detail != "" {
		t.Errorf("detail %+v", g.Events)
	}
	if g.Events[0].CreatedAt.Before(g.Events[2].CreatedAt) {
		t.Error("newest first")
	}
}

func TestHarnessNilPoolIsEmptyNotNull(t *testing.T) {
	h, err := NewStore(nil).Harness(context.Background())
	g, err2 := NewStore(nil).Gate(context.Background(), "log-gap")
	if err != nil || err2 != nil || h.Gates == nil || h.LLM == nil || g.Daily == nil || g.Events == nil {
		t.Fatal(h, g, err, err2)
	}
}

// TS rounded half up; Postgres' round() of a float8 goes to the even neighbour: 100.5 must be 101.
func TestHarnessLLMMedianRoundsHalfUp(t *testing.T) {
	pool := newDB(t)
	put(t, pool, "1.1", "start", "", "", `{"source":"prod","phase":"investigate","run":"prod-run"}`, day)
	for _, ms := range []string{"100", "101"} {
		put(t, pool, "1.1", "llm", "glm", "ok", `{"run":"prod-run","ms":`+ms+`}`, day)
	}
	h, err := NewStore(pool).Harness(context.Background())
	if err != nil || len(h.LLM) != 1 || h.LLM[0].P50 != 101 {
		t.Errorf("%+v %v", h.LLM, err)
	}
}
