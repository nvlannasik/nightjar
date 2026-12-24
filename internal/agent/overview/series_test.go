package overview

import (
	"context"
	"testing"
	"time"
)

func load(t *testing.T, s *Store, r Range, zone string) Overview {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	o, err := s.Load(context.Background(), r, loc)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// A day is the reader's: 23:30 UTC on Dec 8 is already Dec 9 in Jakarta.
func TestSeriesDaysAreTheZonesDays(t *testing.T) {
	s, pool := newStore(t)
	s.now = func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }
	exec(t, pool, `INSERT INTO incidents (alertname, rca, created_at) VALUES ('orders-api', 'r', $1)`, time.Date(2026, 12, 8, 23, 30, 0, 0, time.UTC))
	for zone, day := range map[string]time.Time{
		"UTC":          time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		"Asia/Jakarta": time.Date(2026, 12, 8, 17, 0, 0, 0, time.UTC), // Dec 9, 00:00 +07
	} {
		o := load(t, s, R7d, zone)
		var hit []time.Time
		for _, p := range o.Series {
			if p.Count > 0 {
				hit = append(hit, p.At)
			}
		}
		if len(hit) != 1 || !hit[0].Equal(day) {
			t.Errorf("%s: the incident is in the buckets %v, want %v", zone, hit, day)
		}
	}
	if o := load(t, s, R24h, "Asia/Jakarta"); o.Series[0].At.Minute() != 0 || o.Series[0].At.Location() != time.UTC {
		t.Errorf("hour buckets stay UTC hours: %v", o.Series[0].At)
	}
}

// Across a clock change a day is 23 or 25 hours: every day has one incident, each is counted once, and each bucket starts at its zone's midnight.
func TestSeriesAcrossAClockChange(t *testing.T) {
	for _, tc := range []struct {
		name string
		now  time.Time
		r    Range
	}{
		{"spring forward", time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC), R7d},
		{"fall back", time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC), R7d},
	} {
		s, pool := newStore(t)
		s.now = func() time.Time { return tc.now }
		loc, _ := time.LoadLocation("America/New_York")
		n := tc.now.In(loc)
		for d := -6; d <= 0; d++ { // local noon of each day, today's included
			noonOf := time.Date(n.Year(), n.Month(), n.Day()+d, 12, 0, 0, 0, loc)
			exec(t, pool, `INSERT INTO incidents (alertname, rca, created_at) VALUES ('orders-api', 'r', $1)`, noonOf)
		}
		o := load(t, s, R7d, "America/New_York")
		total := 0
		for i, p := range o.Series {
			want := time.Date(n.Year(), n.Month(), n.Day()+i-(len(o.Series)-1), 0, 0, 0, 0, loc).UTC()
			if !p.At.Equal(want) {
				t.Errorf("%s: bucket %d starts %v, want %v", tc.name, i, p.At, want)
			}
			if p.Count > 1 {
				t.Errorf("%s: bucket %d holds %d", tc.name, i, p.Count)
			}
			total += p.Count
		}
		if total != o.Total || total != 7 {
			t.Errorf("%s: %d in the buckets, total %d, want 7", tc.name, total, o.Total)
		}
	}
}

// Whatever the zone, the buckets add up to the window; an empty bucket is zeros and nulls.
func TestSeriesSumsAreTheWindow(t *testing.T) {
	s, pool := newStore(t)
	h := time.Hour
	for i, sev := range []*string{sp("critical"), sp("Critical"), sp("warning"), sp("HIGH"), sp("info"), nil, sp("critical")} {
		inc(t, pool, "A", nil, sev, time.Duration(3+i*9)*h+17*time.Minute, time.Duration(i)*h)
	}
	inc(t, pool, "open", nil, sp("critical"), 30*h, -1)
	for i, v := range []string{"recovered", "worse", "inconclusive", "recovered"} {
		at := noon.Add(-time.Duration(5+i*20) * h)
		exec(t, pool, `INSERT INTO remediations (id, incident_id, action, params, status, created_at) VALUES ($1,1,'x','{}','succeeded',$2)`, i+1, at)
		exec(t, pool, `INSERT INTO remediation_checks (remediation_id, channel, thread_ts, target, due_at, verdict, created_at) VALUES ($1,'c','t','{}',$2,$3,$2)`, i+1, at, v)
	}
	for i, b := range []string{"heavy", "heavy", "free", "gone"} {
		exec(t, pool, `INSERT INTO llm_usage (created_at, backend, model, input_tokens, output_tokens, cache_read_tokens) VALUES ($1,$2,'m',1000,$3,7)`,
			noon.Add(-time.Duration(2+i*17)*h), b, 10*(i+1))
	}
	for _, zone := range []string{"UTC", "Asia/Jakarta", "America/New_York", "Pacific/Kiritimati", "Pacific/Pago_Pago"} {
		for _, r := range []Range{R24h, R7d, R30d} {
			o := load(t, s, r, zone)
			var c, cr, w, lo, res, chk, held int
			var tok int64
			empty := false
			for _, p := range o.Series {
				c, cr, w, lo, res, chk, held, tok = c+p.Count, cr+p.Critical, w+p.Warning, lo+p.Lower, res+p.Resolved, chk+p.Checked, held+p.Held, tok+p.Tokens
				if p.Count == 0 && p.Tokens == 0 {
					empty = empty || (p.MTTRMs == nil && p.Checked == 0 && len(p.Backends) == 0)
				}
			}
			v := o.Verdicts
			if c != o.Total || cr+w+lo != o.Total || res != o.Resolved || chk != v.Recovered+v.Unchanged+v.Worse || held != v.Recovered ||
				tok != o.Tokens.Input+o.Tokens.Output || o.Total == 0 {
				t.Errorf("%s %s: buckets count %d (%d+%d+%d) resolved %d checked %d held %d tokens %d; window %d %d %+v %d", zone, r,
					c, cr, w, lo, res, chk, held, tok, o.Total, o.Resolved, v, o.Tokens.Input+o.Tokens.Output)
			}
			if r == R30d && (cr != 4 || w != 2 || lo != 2) {
				t.Errorf("%s: critical %d warning %d lower %d, want 4 2 2 (case-blind; high is a warning; none is lower)", zone, cr, w, lo)
			}
			if r == R30d && !empty {
				t.Errorf("%s %s: no empty bucket to read", zone, r)
			}
		}
	}
}
