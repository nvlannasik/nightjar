package incidents

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
)

var listT0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// seed inserts one incident and returns its id; nil sev/cl are NULL.
func seedInc(t *testing.T, pool *pgxpool.Pool, alert string, at time.Time, sev, cl *string, resolved bool) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(context.Background(),
		`INSERT INTO incidents (alertname, namespace, severity, cluster, rca, created_at, resolved_at)
		 VALUES ($1, 'ns-'||$1, $2, $3, 'rca', $4, CASE WHEN $5 THEN $4::timestamptz ELSE NULL END) RETURNING id`,
		alert, sev, cl, at, resolved).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func seedCheck(t *testing.T, pool *pgxpool.Pool, incident int64, verdict string) {
	t.Helper()
	var rid int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO remediations (incident_id, action, params, status) VALUES ($1, 'a', '{}', 'succeeded') RETURNING id`,
		incident).Scan(&rid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO remediation_checks (remediation_id, incident_id, channel, thread_ts, target, due_at, verdict)
		 VALUES ($1, $2, 'c', 't', '{}', now(), $3)`, rid, incident, verdict); err != nil {
		t.Fatal(err)
	}
}

func ids(p Page) []int64 {
	out := []int64{}
	for _, r := range p.Rows {
		out = append(out, r.ID)
	}
	return out
}

func TestListFilters(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	crit, unk := sp("critical"), sp("warning")
	a := seedInc(t, pool, "A", listT0, crit, nil, false) // NULL cluster = dev
	b := seedInc(t, pool, "B", listT0.Add(time.Hour), unk, sp("stg"), true)
	c := seedInc(t, pool, "C", listT0.Add(2*time.Hour), nil, sp("dev"), false) // NULL severity
	seedCheck(t, pool, a, "worse")
	seedCheck(t, pool, a, "worse")
	seedCheck(t, pool, a, "recovered")
	tm := func(d time.Duration) *time.Time { x := listT0.Add(d); return &x }
	cases := []struct {
		name string
		f    Filter
		want []int64
	}{
		{"none", Filter{}, []int64{c, b, a}},
		{"alertname", Filter{Alertname: sp("B")}, []int64{b}},
		{"namespace", Filter{Namespace: sp("ns-C")}, []int64{c}},
		{"severity", Filter{Severity: sp("critical")}, []int64{a}},
		{"severity unknown is NULL", Filter{Severity: sp("unknown")}, []int64{c}},
		{"open", Filter{State: sp(StateOpen)}, []int64{c, a}},
		{"resolved", Filter{State: sp(StateResolved)}, []int64{b}},
		{"verdict appears once", Filter{Verdict: sp("worse")}, []int64{a}},
		{"cluster dev reads NULL as dev", Filter{Cluster: sp("dev")}, []int64{c, a}},
		{"cluster stg", Filter{Cluster: sp("stg")}, []int64{b}},
		{"from is inclusive", Filter{From: tm(time.Hour)}, []int64{c, b}},
		{"to is exclusive", Filter{To: tm(time.Hour)}, []int64{a}},
	}
	for _, tc := range cases {
		p, err := s.List(context.Background(), tc.f)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := ids(p); fmt.Sprint(got) != fmt.Sprint(tc.want) || p.Total != len(tc.want) {
			t.Errorf("%s: ids %v total %d, want %v", tc.name, got, p.Total, tc.want)
		}
	}
	p, _ := s.List(context.Background(), Filter{Alertname: sp("A")})
	if *p.Rows[0].Cluster != "dev" {
		t.Errorf("NULL cluster read as %v", p.Rows[0].Cluster)
	}
	// no local cluster: a NULL stays null and never matches a name
	p, _ = New(pool, cluster0).List(context.Background(), Filter{Alertname: sp("A")})
	if p.Rows[0].Cluster != nil {
		t.Errorf("no local: cluster %v", *p.Rows[0].Cluster)
	}
	if p, _ = New(pool, cluster0).List(context.Background(), Filter{Cluster: sp("dev")}); p.Total != 1 {
		t.Errorf("no local, cluster=dev: total %d (only the row that says dev)", p.Total)
	}
}

func TestListPaging(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	for i := range 23 {
		seedInc(t, pool, "P", listT0.Add(time.Duration(i)*time.Minute), nil, nil, false)
	}
	for _, tc := range []struct {
		page, rows int
		more       bool
	}{{0, 10, true}, {1, 10, true}, {2, 10, true}, {3, 3, false}, {4, 0, false}} {
		p, err := s.List(context.Background(), Filter{Page: tc.page})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Rows) != tc.rows || p.HasMore != tc.more || p.Total != 23 || p.Capped {
			t.Errorf("page %d: rows %d more %v total %d capped %v", tc.page, len(p.Rows), p.HasMore, p.Total, p.Capped)
		}
	}
}

func TestListOrderIsStable(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	for range 25 {
		seedInc(t, pool, "S", listT0, nil, nil, false)
	}
	var all []int64
	for pg := 1; pg <= 3; pg++ {
		p, err := s.List(context.Background(), Filter{Page: pg})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, ids(p)...)
	}
	if len(all) != 25 {
		t.Fatalf("%d rows over three pages", len(all))
	}
	for i := 1; i < len(all); i++ {
		if all[i] >= all[i-1] {
			t.Fatalf("not id DESC within one created_at: %v", all)
		}
	}
}

func TestCountOpen(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	seedInc(t, pool, "old", listT0.AddDate(-1, 0, 0), nil, nil, false)
	seedInc(t, pool, "new", listT0, nil, nil, false)
	seedInc(t, pool, "done", listT0, nil, nil, true)
	n, capped, err := s.CountOpen(context.Background())
	if err != nil || n != 2 || capped {
		t.Fatalf("n=%d capped=%v err=%v", n, capped, err)
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO incidents (alertname, rca) SELECT 'x', 'r' FROM generate_series(1, $1)`, OpenCap); err != nil {
		t.Fatal(err)
	}
	if n, capped, _ = s.CountOpen(context.Background()); n != OpenCap || !capped {
		t.Fatalf("past the cap: n=%d capped=%v", n, capped)
	}
}

func TestListNoPool(t *testing.T) {
	s := New(nil, cluster.Registry{})
	p, err := s.List(context.Background(), Filter{})
	if err != nil || p.Rows == nil || len(p.Rows) != 0 || p.Total != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	if n, c, err := s.CountOpen(context.Background()); n != 0 || c || err != nil {
		t.Fatal(n, c, err)
	}
}

func TestListQ(t *testing.T) {
	pool := newDB(t)
	s := New(pool, multi)
	ins := func(alert, ns, root, rca string) int64 {
		return seed(t, pool, `INSERT INTO incidents (alertname, namespace, root_cause, rca) VALUES ($1, $2, $3, $4) RETURNING id`, alert, ns, root, rca)
	}
	byAlert := ins("KubeApiServerDown", "shop", "", "")
	byNS := ins("Other", "orders-api", "", "")
	byRoot := ins("Other", "x", "Disk pressure on node-b", "")
	byRCA := ins("Other", "x", "", "the pod was OOMKilled at 100% of its limit")
	under := ins("Other", "x", "", "a_b")
	any := ins("Other", "x", "", "aXb")
	back := ins("Other", "x", "", `C:\temp`)
	cases := []struct {
		q    *string
		want []int64
	}{
		{sp("apiserver"), []int64{byAlert}},
		{sp("ORDERS-api"), []int64{byNS}},
		{sp("disk pressure"), []int64{byRoot}},
		{sp("oomkilled"), []int64{byRCA}},
		{sp("100%"), []int64{byRCA}},
		{sp("%"), []int64{byRCA}},
		{sp("a_b"), []int64{under}},
		{sp(`\temp`), []int64{back}},
		{sp(" apiserver "), []int64{byAlert}},
		{sp(""), []int64{back, any, under, byRCA, byRoot, byNS, byAlert}},
		{sp("  "), []int64{back, any, under, byRCA, byRoot, byNS, byAlert}},
		{nil, []int64{back, any, under, byRCA, byRoot, byNS, byAlert}},
	}
	for _, tc := range cases {
		p, err := s.List(context.Background(), Filter{Q: tc.q, Page: 1})
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(p); fmt.Sprint(got) != fmt.Sprint(tc.want) || p.Total != len(tc.want) {
			t.Errorf("q %v: %v total %d, want %v", tc.q, got, p.Total, tc.want)
		}
	}
}
