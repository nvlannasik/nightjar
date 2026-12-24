package vm

import (
	"context"
	"time"
)

// Week is the span LowestWeek reads, cut into WeekBuckets buckets of BucketHours.
const (
	WeekHours   = 168
	BucketHours = 6
	WeekBuckets = WeekHours / BucketHours
)

// LowestWeek is, for every host of names that has history points in the last week, the lowest available memory in
// Mi of each of its WeekBuckets six-hour buckets ending at now, oldest first; nil where the host reported none
// (no report is not no memory). A host with no points is absent from the answer. One query for all hosts.
// The buckets, the comparison and the rounding are those of hosts.Week's Lowest, which reads one host's points.
func (s *Store) LowestWeek(ctx context.Context, names []string, now time.Time) (map[string][]*int, error) {
	out := map[string][]*int{}
	if s.pool == nil || len(names) == 0 {
		return out, nil
	}
	// A point is in bucket floor((at - start) / 6h) of the week that starts 168 h before now; History's bound is
	// the same strict "after start".
	rows, err := s.pool.Query(ctx,
		`SELECT host, floor(extract(epoch FROM (at - ($2::timestamptz - make_interval(hours => $3)))) / ($4 * 3600))::int AS i,
		        min((point->>'memAvailable')::float8)
		   FROM vm_host_history
		  WHERE host = ANY($1) AND at > $2::timestamptz - make_interval(hours => $3)
		  GROUP BY 1, 2`, names, now, WeekHours, BucketHours)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var host string
		var i int
		var low *float64
		if err := rows.Scan(&host, &i, &low); err != nil {
			return nil, err
		}
		if _, ok := out[host]; !ok {
			out[host] = make([]*int, WeekBuckets)
		}
		if low != nil && i >= 0 && i < WeekBuckets {
			m := int(JSRound(*low / Mib))
			out[host][i] = &m
		}
	}
	return out, rows.Err()
}
