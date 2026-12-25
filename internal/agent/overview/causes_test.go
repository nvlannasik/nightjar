package overview

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// cause adds a cause and returns its id; inc below makes the incidents behind it.
func cause(t *testing.T, s *Store, label string) int64 {
	t.Helper()
	var id int64
	if err := s.pool.QueryRow(context.Background(), `INSERT INTO causes (label) VALUES ($1) RETURNING id`, label).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// incWith adds an incident created ago before noon, with a cause and a parent (0 for none).
func incWith(t *testing.T, s *Store, alert string, ago time.Duration, cause, parent int64) int64 {
	t.Helper()
	var c, p *int64
	if cause != 0 {
		c = &cause
	}
	if parent != 0 {
		p = &parent
	}
	var id int64
	if err := s.pool.QueryRow(context.Background(), `INSERT INTO incidents (alertname, rca, created_at, cause_id, parent_id) VALUES ($1,'r',$2,$3,$4) RETURNING id`,
		alert, noon.Add(-ago), c, p).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestCausesAddUpToTheTotalAndAreTheFiveLargest(t *testing.T) {
	s, _ := newStore(t)
	h := time.Hour
	// six causes: cause k has k incidents, except that 1 and 2 tie at 2 (last seen decides, then the id);
	// the children are counted under their parent's cause, as the total counts them
	var cs [7]int64
	for k := 1; k <= 6; k++ {
		cs[k] = cause(t, s, fmt.Sprintf("cause %d", k))
	}
	n := 0
	add := func(k int, alert string, ago time.Duration) int64 {
		n++
		return incWith(t, s, alert, ago, cs[k], 0)
	}
	add(1, "A", 10*h)
	add(1, "B", 9*h) // last seen 9 h ago, 2 incidents
	add(2, "A", 8*h)
	add(2, "A", 2*h) // last seen 2 h ago, 2 incidents, 1 alert: ranks above cause 1
	for i := 0; i < 3; i++ {
		add(3, fmt.Sprintf("C%d", i), time.Duration(i+1)*h)
	}
	p := add(4, "D", 3*h)
	incWith(t, s, "Dchild", 2*h, 0, p) // a child has none of its own: it counts under cause 4
	incWith(t, s, "Dchild2", 2*h, 0, p)
	incWith(t, s, "Dchild3", 2*h, 0, p) // cause 4: 4 incidents
	for i := 0; i < 5; i++ {
		add(5, "E", time.Duration(i+1)*h) // 5 incidents, 1 alert
	}
	add(6, "F", 24*h) // 1 incident: the sixth, left out
	incWith(t, s, "None", h, 0, 0)
	incWith(t, s, "None2", h, 0, 0)
	incWith(t, s, "OutOfWindow", 31*24*h, cs[6], 0)

	o, err := s.Load(context.Background(), R30d, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Causes) != 5 {
		t.Fatalf("%d causes: %+v", len(o.Causes), o.Causes)
	}
	order := []int64{cs[5], cs[4], cs[3], cs[2], cs[1]}
	for i, id := range order {
		if o.Causes[i].ID != id {
			t.Errorf("place %d is cause %d (%s), want %d", i, o.Causes[i].ID, o.Causes[i].Label, id)
		}
	}
	if c := o.Causes[1]; c.Incidents != 4 || c.Alerts != 4 || !c.LastSeen.Equal(noon.Add(-2*h)) || c.Label != "cause 4" {
		t.Errorf("cause 4: %+v", c)
	}
	if c := o.Causes[0]; c.Incidents != 5 || c.Alerts != 1 {
		t.Errorf("cause 5: %+v", c)
	}
	sum := 0
	for _, c := range o.Causes {
		sum += c.Incidents
	}
	// the sixth cause has one incident in the window, which the list leaves out: total = five + sixth + without
	if o.WithoutCause != 2 || sum+1+o.WithoutCause != o.Total {
		t.Errorf("five %d + one + without %d != total %d", sum, o.WithoutCause, o.Total)
	}
}

func TestACausesWindowIsTheTotalsWindow(t *testing.T) {
	s, _ := newStore(t)
	c := cause(t, s, "shop is down")
	incWith(t, s, "A", time.Hour, c, 0)
	incWith(t, s, "A", 8*24*time.Hour, c, 0) // outside 7d
	o, err := s.Load(context.Background(), R7d, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Causes) != 1 || o.Causes[0].Incidents != 1 || o.WithoutCause != 0 || o.Total != 1 {
		t.Errorf("%+v %d %d", o.Causes, o.WithoutCause, o.Total)
	}
	e, _ := newStore(t)
	if o, _ := e.Load(context.Background(), R7d, time.UTC); o.Causes == nil {
		t.Error("no causes must be an empty list, not nil")
	}
}
