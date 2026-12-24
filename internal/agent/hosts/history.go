package hosts

import (
	"fmt"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
)

const (
	historyHours = vm.WeekHours
	bucketHours  = vm.BucketHours
	movedHours   = 24
	// summarizeHistory names at most this many services and processes.
	movedServices  = 8
	movedProcesses = 10
)

// Bucket is the lowest available memory seen in the six hours ending At; Mi is nil for a bucket in which the
// host reported nothing (E5: "no report" and "no memory left" are different facts).
type Bucket struct {
	At time.Time
	Mi *int
}

// Moved is a service or process whose memory moved by 10Mi or more in the last 24 hours.
type Moved struct{ Name, Start, End, Change string }

// RootDisk is where the root disk stands and, when it is filling, how fast.
type RootDisk struct {
	UsedPercent  float64
	ChangePerDay *string
	DaysToFull   *float64
	Forecast     *string
}

// History is a host's week: the figures of TS historyPanel. Lowest is empty when the host has no points.
type History struct {
	Lowest   []Bucket
	Moved    []Moved
	RootDisk *RootDisk
	Gaps     []string
}

// Week is TS historyPanel's data (its chart's buckets, its moved table, its disk line, its silences) for the
// points of the last 168 hours, oldest first, as of now.
func Week(points []vm.StoredPoint, now time.Time) History {
	h := History{Lowest: []Bucket{}, Moved: []Moved{}, Gaps: []string{}}
	if len(points) == 0 {
		return h
	}
	h.Lowest = lowestAvailable(points, now)
	var day []vm.StoredPoint
	for _, p := range points {
		if p.At.After(now.Add(-movedHours * time.Hour)) {
			day = append(day, p)
		}
	}
	for _, g := range vm.Movers(day, func(p vm.HistoryPoint) []vm.Named { return p.Units }, false, movedServices) {
		h.Moved = append(h.Moved, Moved{g.Name, g.Start, g.End, g.Change})
	}
	for _, g := range vm.Movers(day, func(p vm.HistoryPoint) []vm.Named { return p.Procs }, true, movedProcesses) {
		name := g.Name
		if g.Where != "" { // TS wrote "name (undefined)" for a process with no unit; there is nothing to say
			name = fmt.Sprintf("%s (%s)", g.Name, g.Where)
		}
		h.Moved = append(h.Moved, Moved{name, g.Start, g.End, g.Change})
	}
	if d := vm.DiskTrendOf(points); d != nil {
		r := RootDisk{UsedPercent: d.UsedPercentNow}
		if d.Filling {
			r.ChangePerDay, r.DaysToFull = &d.ChangePerDay, &d.DaysToFull
		} else {
			r.Forecast = &d.Forecast
		}
		h.RootDisk = &r
	}
	h.Gaps = append(h.Gaps, vm.Gaps(points)...)
	return h
}

// lowestAvailable is TS lowestAvailableBuckets: six-hour buckets of the LOWEST available memory, oldest
// first. It is the number that pages, not an average.
func lowestAvailable(points []vm.StoredPoint, now time.Time) []Bucket {
	span := bucketHours * time.Hour
	out := []Bucket{}
	for t := now.Add(-historyHours * time.Hour); t.Before(now); t = t.Add(span) {
		var low *float64
		for _, p := range points {
			if p.At.Before(t) || !p.At.Before(t.Add(span)) || p.Point.MemAvailable == nil {
				continue
			}
			if low == nil || *p.Point.MemAvailable < *low {
				low = p.Point.MemAvailable
			}
		}
		b := Bucket{At: t.Add(span)}
		if low != nil {
			m := int(vm.JSRound(*low / vm.Mib))
			b.Mi = &m
		}
		out = append(out, b)
	}
	return out
}
