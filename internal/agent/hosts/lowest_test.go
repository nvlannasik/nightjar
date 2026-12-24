package hosts

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/migrations"
	"github.com/nvlannasik/nightjar/pkg/db"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
)

// The week every host's card shows is the host page's own: same buckets, same rounding, same "nothing reported".
func TestLowestWeekIsTheHostPagesBuckets(t *testing.T) {
	pool := dbtest.NewDB(t)
	if err := db.Migrate(t.Context(), pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	h := time.Hour
	mem := func(mi float64) *float64 { b := mi * vm.Mib; return &b }
	hosts := map[string][]vm.StoredPoint{
		"node-b": {
			{At: now.Add(-168 * h), Point: vm.HistoryPoint{MemAvailable: mem(1)}},                    // the week's edge: out
			{At: now.Add(-168*h + time.Microsecond), Point: vm.HistoryPoint{MemAvailable: mem(900)}}, // in bucket 0
			{At: now.Add(-168*h + 3*h), Point: vm.HistoryPoint{MemAvailable: mem(700.5)}},            // rounds up
			{At: now.Add(-168*h + 6*h), Point: vm.HistoryPoint{MemAvailable: mem(0)}},                // bucket 1: no memory left is not no report
			{At: now.Add(-100 * h), Point: vm.HistoryPoint{MemAvailable: mem(400.4)}},
			{At: now.Add(-100*h + time.Minute), Point: vm.HistoryPoint{MemAvailable: mem(350.4)}},
			{At: now.Add(-100*h + 2*time.Minute), Point: vm.HistoryPoint{}}, // a point without memory
			{At: now.Add(-time.Minute), Point: vm.HistoryPoint{MemAvailable: mem(123)}},
		},
		"vm-1": {{At: now.Add(-3 * h), Point: vm.HistoryPoint{}}}, // points, none with memory: 28 nulls, not none
	}
	for name, pts := range hosts {
		for _, p := range pts {
			b, _ := json.Marshal(p.Point)
			if _, err := pool.Exec(context.Background(), `INSERT INTO vm_host_history (host, at, point) VALUES ($1, $2, $3)`, name, p.At, string(b)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := pool.Exec(context.Background(), `INSERT INTO vm_host_history (host, at, point) VALUES ('other', $1, '{"memAvailable": 5}')`, now.Add(-h)); err != nil {
		t.Fatal(err)
	}
	got, err := vm.NewStore(pool).LowestWeek(context.Background(), []string{"node-b", "vm-1", "silent"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["silent"] != nil || got["other"] != nil {
		t.Fatalf("hosts answered: %v (a host with no points is absent; one not asked for is not read)", len(got))
	}
	for name, pts := range hosts {
		// what the host page is given: History reads the points strictly after the week's start
		read := slices.DeleteFunc(slices.Clone(pts), func(p vm.StoredPoint) bool { return !p.At.After(now.Add(-168 * time.Hour)) })
		var want []*int
		for _, b := range Week(read, now).Lowest {
			want = append(want, b.Mi)
		}
		if len(want) != 28 {
			t.Fatalf("%s: the page has %d buckets", name, len(want))
		}
		if !slices.EqualFunc(got[name], want, func(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }) {
			t.Errorf("%s: the card has %v, the host page %v", name, deref(got[name]), deref(want))
		}
	}
}

func deref(s []*int) []int {
	out := make([]int, len(s))
	for i, p := range s {
		out[i] = -1
		if p != nil {
			out[i] = *p
		}
	}
	return out
}
