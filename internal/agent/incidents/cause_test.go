package incidents

import (
	"context"
	"slices"
	"testing"
	"time"
)

// A world: cause 1 "orders-api runs out of memory" behind top-level incidents a and b (b with a child c), and a
// child d of a; cause 2 behind e; incident f has none.
type causeWorld struct {
	cause1, cause2, a, b, c, d, e, f int64
}

func newCauseWorld(t *testing.T, s *Store) causeWorld {
	t.Helper()
	pool := s.pool
	var w causeWorld
	w.cause1 = seed(t, pool, `INSERT INTO causes (label) VALUES ('orders-api runs out of memory') RETURNING id`)
	w.cause2 = seed(t, pool, `INSERT INTO causes (label) VALUES ('shop certificate expired') RETURNING id`)
	now := time.Now()
	ins := func(alert string, ago time.Duration, headline *string, cause, parent *int64) int64 {
		return seed(t, pool, `INSERT INTO incidents (alertname, namespace, rca, created_at, headline, cause_id, parent_id)
			VALUES ($1, 'shop', 'rca', $2, $3, $4, $5) RETURNING id`, alert, now.Add(-ago), headline, cause, parent)
	}
	w.a = ins("PodOOM", 5*time.Hour, sp("orders-api keeps getting killed"), &w.cause1, nil)
	w.b = ins("HighMemory", 4*time.Hour, nil, &w.cause1, nil)
	w.c = ins("PodRestarts", 3*time.Hour, nil, nil, &w.b)
	w.d = ins("Latency", 2*time.Hour, nil, nil, &w.a)
	w.e = ins("CertExpiring", time.Hour, sp("shop serves an expired certificate"), &w.cause2, nil)
	w.f = ins("Other", 30*time.Minute, nil, nil, nil)
	return w
}

func TestAChildShowsItsParentsHeadlineAndCauseInTheList(t *testing.T) {
	s := New(newDB(t), cluster0)
	w := newCauseWorld(t, s)
	pg, err := s.List(context.Background(), Filter{Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	by := map[int64]Row{}
	for _, r := range pg.Rows {
		by[r.ID] = r
	}
	if r := by[w.d]; r.Headline == nil || *r.Headline != "orders-api keeps getting killed" || r.Cause == nil || r.Cause.ID != w.cause1 || r.Cause.Label != "orders-api runs out of memory" {
		t.Errorf("child d: %+v", r)
	}
	if r := by[w.c]; r.Headline != nil || r.Cause == nil || r.Cause.ID != w.cause1 {
		t.Errorf("child c has its parent's cause and no headline: %+v", r)
	}
	if r := by[w.f]; r.Headline != nil || r.Cause != nil {
		t.Errorf("f has neither: %+v", r)
	}
}

func TestTheCauseFilterIncludesChildrenAndCombines(t *testing.T) {
	s := New(newDB(t), cluster0)
	w := newCauseWorld(t, s)
	list := func(f Filter) []int64 {
		f.Page = 1
		pg, err := s.List(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		got := ids(pg)
		if pg.Total != len(got) {
			t.Errorf("total %d for %d rows", pg.Total, len(got))
		}
		slices.Sort(got)
		return got
	}
	want := []int64{w.a, w.b, w.c, w.d}
	if got := list(Filter{Cause: &w.cause1}); !slices.Equal(got, want) {
		t.Errorf("cause 1: %v, want %v", got, want)
	}
	if got := list(Filter{Cause: &w.cause1, Alertname: sp("PodRestarts")}); !slices.Equal(got, []int64{w.c}) {
		t.Errorf("cause 1 and an alert: %v", got)
	}
	none := w.cause2 + 100
	if got := list(Filter{Cause: &none}); len(got) != 0 {
		t.Errorf("an id nobody has: %v", got)
	}
}

func TestQFindsAHeadlineAndACauseLabelAParentsForAChild(t *testing.T) {
	s := New(newDB(t), cluster0)
	w := newCauseWorld(t, s)
	q := func(text string) []int64 {
		pg, err := s.List(context.Background(), Filter{Q: &text, Page: 1})
		if err != nil {
			t.Fatal(err)
		}
		got := ids(pg)
		slices.Sort(got)
		return got
	}
	if got := q("getting killed"); !slices.Equal(got, []int64{w.a, w.d}) {
		t.Errorf("headline: %v", got)
	}
	if got := q("RUNS OUT OF"); !slices.Equal(got, []int64{w.a, w.b, w.c, w.d}) {
		t.Errorf("label: %v", got)
	}
	if got := q("expired%"); len(got) != 0 {
		t.Errorf("a percent sign is a character: %v", got)
	}
}

func TestCauseOthersCountsOtherTopLevelIncidentsOfThirtyDays(t *testing.T) {
	s := New(newDB(t), cluster0)
	w := newCauseWorld(t, s)
	// an old one and a child of its own never count
	seed(t, s.pool, `INSERT INTO incidents (alertname, rca, created_at, cause_id) VALUES ('Old', 'r', now() - interval '31 days', $1) RETURNING id`, w.cause1)
	cases := []struct {
		name string
		id   int64
		want *int
	}{{"a", w.a, ip(1)}, {"b", w.b, ip(1)}, {"child c counts like its parent b", w.c, ip(1)}, {"child d", w.d, ip(1)},
		{"alone", w.e, ip(0)}, {"no cause", w.f, nil}}
	for _, tc := range cases {
		d, err := s.Detail(context.Background(), tc.id)
		if err != nil || d == nil {
			t.Fatal(tc.name, d, err)
		}
		if (d.CauseOthers == nil) != (tc.want == nil) || (tc.want != nil && *d.CauseOthers != *tc.want) {
			t.Errorf("%s: cause_others %v, want %v", tc.name, d.CauseOthers, tc.want)
		}
	}
	d, _ := s.Detail(context.Background(), w.c)
	if d.Cause == nil || d.Cause.ID != w.cause1 || d.Headline != nil {
		t.Errorf("detail of a child: %+v %v", d.Cause, d.Headline)
	}
	d, _ = s.Detail(context.Background(), w.a)
	if d.Headline == nil || *d.Headline != "orders-api keeps getting killed" {
		t.Errorf("own headline: %v", d.Headline)
	}
}

func ip(n int) *int { return &n }
