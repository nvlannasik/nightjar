// Package overview reads the dashboard's Overview page: one window of incidents, remediations, feedback and
// token spend, and the equal window before it (TS dashboard/queries.ts overview()).
package overview

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
)

// Range is the window the page asks for.
type Range string

// The three windows. An unknown one never reaches the store: the API refuses it.
const (
	R24h Range = "24h"
	R7d  Range = "7d"
	R30d Range = "30d"
)

// spec is one window: its length in hours (a count of hours, not "7 days": an interval of days follows the
// session's zone across a DST change) and the series' bucket.
type spec struct {
	hours  int
	bucket string
}

var specs = map[Range]spec{R24h: {24, "hour"}, R7d: {7 * 24, "day"}, R30d: {30 * 24, "day"}}

// Valid reports whether r is one of the three windows.
func (r Range) Valid() bool { _, ok := specs[r]; return ok }

// Bucket is what one point of the series covers: "hour" or "day".
func (r Range) Bucket() string { return specs[r].bucket }

// Point is one bucket of the series; At is its start (an instant, UTC). The incidents are those created in
// the bucket, and Critical + Warning + Lower is Count. Checked and Held are the checks created in it;
// Backends is its calls' tokens by backend, for the caller to price (the store has no prices).
type Point struct {
	At                       time.Time
	Count                    int
	Critical, Warning, Lower int
	Resolved                 int
	MTTRMs                   *float64
	Checked, Held            int
	Tokens                   int64
	Backends                 []BackendTokens
}

// BackendTokens is one backend's calls in a bucket.
type BackendTokens struct {
	Backend                  string
	Input, Output, CacheRead int64
}

type SeverityCount struct {
	Severity string
	Count    int
}

// Recurring is an alert that fired often in the window; a NULL namespace is its own row.
type Recurring struct {
	Alertname string
	Namespace *string
	Count     int
	LastSeen  time.Time
}

// Cause is a cause behind incidents of the window; Alerts is how many different alert names, LastSeen the newest
// incident's created_at.
type Cause struct {
	ID        int64
	Label     string
	Incidents int
	Alerts    int
	LastSeen  time.Time
}

// Tokens is the window's spend: the totals cover every call, ByBackend only its 20 largest backend/model pairs.
type Tokens struct {
	Calls                                   int
	Input, Output, CacheRead, CacheCreation int64
	ByBackend                               []usage.Line
}

// Overview is the contract's Overview. MTTRMs runs from the alert's own start to resolved_at, over the rows with
// both; it is nil when there is none: "none resolved" and "resolved at once" are opposite readings.
type Overview struct {
	Range  Range
	Bucket string
	Series []Point
	Total  int
	// Resolved is the part of Total with a resolved_at.
	Resolved     int
	MTTRMs       *float64
	Severity     []SeverityCount
	Remediations struct{ Succeeded, Failed int }
	// Verdicts counts checks by what they concluded; a check with none is Pending and nothing else.
	Verdicts  struct{ Recovered, Unchanged, Worse, Inconclusive, Pending int }
	Feedback  struct{ Total, Resolved int }
	Recurring []Recurring
	// Causes are the five behind most of the window's incidents; WithoutCause is the part of Total with none.
	Causes       []Cause
	WithoutCause int
	Tokens       Tokens
	// Previous is the window of equal length right before this one, half-open so no row is in both.
	Previous struct {
		Total, Open   int
		MTTRMs        *float64
		FeedbackTotal int
	}
}

// Store reads the Overview. A nil pool answers an empty one, as the other stores do.
type Store struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool, now: time.Now} }

// Load reads every figure of window r in one snapshot, all measured from the same instant. A day bucket is a
// calendar day of loc (nil is UTC); an hour bucket is a UTC hour whatever loc is, and nothing but the series
// depends on it.
func (s *Store) Load(ctx context.Context, r Range, loc *time.Location) (Overview, error) {
	sp := specs[r]
	o := Overview{Range: r, Bucket: sp.bucket, Series: []Point{}, Severity: []SeverityCount{}, Recurring: []Recurring{}, Causes: []Cause{},
		Tokens: Tokens{ByBackend: []usage.Line{}}}
	if s.pool == nil || sp.hours == 0 {
		return o, nil
	}
	if err := s.read(ctx, sp, zoneOf(sp, loc), &o); err != nil {
		return Overview{}, err
	}
	return o, nil
}

// zoneOf is the zone name the series is bucketed in: UTC for an hour bucket and for no zone at all.
func zoneOf(sp spec, loc *time.Location) string {
	if sp.bucket != "day" || loc == nil {
		return "UTC"
	}
	return loc.String()
}
