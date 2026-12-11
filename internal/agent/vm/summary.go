package vm

import (
	"fmt"
	"math"
	"slices"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

const (
	samples    = 12      // samples of the headline series the model gets
	gapSeconds = 15 * 60 // a longer gap between points means the host or its agent stopped reporting
)

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}

func fptr(v any) *float64 {
	if f, ok := num(v); ok {
		return &f
	}
	return nil
}

// HistoryPointOf is the point a heartbeat's snapshot (vm-agent snapshot(), version 3+) is stored as
// (TS historyPoint). Nil when it holds nothing worth a row.
func HistoryPointOf(snap map[string]any) *HistoryPoint {
	if snap == nil {
		return nil
	}
	mem, _ := snap["memory"].(map[string]any)
	disk, _ := snap["rootDisk"].(map[string]any)
	p := HistoryPoint{
		MemTotal: fptr(mem["totalBytes"]), MemAvailable: fptr(mem["availableBytes"]),
		Anon: fptr(mem["anonBytes"]), Cache: fptr(mem["cachedBytes"]), Pods: fptr(snap["kubepodsMemoryBytes"]),
		DiskTotal: fptr(disk["totalBytes"]), DiskAvailable: fptr(disk["availableBytes"]),
	}
	var units, procs NamedMap
	us, _ := snap["units"].([]any)
	for _, e := range us {
		u, _ := e.(map[string]any)
		name, isStr := u["unit"].(string)
		if b, ok := num(u["memoryBytes"]); isStr && ok {
			units = units.set(name, b)
		}
	}
	ps, _ := snap["processes"].([]any)
	for _, e := range ps {
		x, _ := e.(map[string]any)
		name, isStr := x["name"].(string)
		b, ok := num(x["rssBytes"])
		if !isStr || !ok {
			continue
		}
		where := "unknown"
		if u, isU := x["unit"].(string); isU {
			where = u
			if u == "kubepods" {
				where = "pod"
			}
		}
		procs = procs.add(name+"@"+where, b)
	}
	if len(units) > 0 {
		p.Units = units
	}
	if len(procs) > 0 {
		p.Procs = procs
	}
	if l, ok := snap["load"].([]any); ok && len(l) > 0 {
		p.Load1 = fptr(l[0])
	}
	if p.empty() {
		return nil
	}
	return &p
}

func (p HistoryPoint) empty() bool {
	return p.MemTotal == nil && p.MemAvailable == nil && p.Anon == nil && p.Cache == nil && p.Pods == nil &&
		p.Units == nil && p.Procs == nil && p.DiskTotal == nil && p.DiskAvailable == nil && p.Load1 == nil
}

// add is `m[k] = (m[k] ?? 0) + v` on a JS object: a key keeps the position it first had.
func (m NamedMap) add(k string, v float64) NamedMap {
	for i := range m {
		if m[i].Key == k {
			m[i].Val += v
			return m
		}
	}
	return append(m, Named{k, v})
}

// set is `m[k] = v`.
func (m NamedMap) set(k string, v float64) NamedMap {
	for i := range m {
		if m[i].Key == k {
			m[i].Val = v
			return m
		}
	}
	return append(m, Named{k, v})
}

func edges(xs []float64) (first, last float64) {
	k := int(math.Max(1, math.Min(edge, math.Floor(float64(len(xs))/3))))
	return mean(xs[:k]), mean(xs[len(xs)-k:])
}

// sampleIdx is evenly spaced indices over n points, always including the first and the last.
func sampleIdx(n, k int) []int {
	var out []int
	if n <= k {
		for i := range n {
			out = append(out, i)
		}
		return out
	}
	for i := range k {
		j := int(JSRound(float64(i*(n-1)) / float64(k-1)))
		if !slices.Contains(out, j) {
			out = append(out, j)
		}
	}
	return out
}

func usedOf(p HistoryPoint) *float64 {
	if p.MemTotal == nil || p.MemAvailable == nil {
		return nil
	}
	u := *p.MemTotal - *p.MemAvailable
	return &u
}

// Map is the root disk as the model reads it (TS diskTrend's object).
func (d DiskTrend) Map() map[string]any {
	out := map[string]any{"usedPercentStart": d.UsedPercentStart, "usedPercentNow": d.UsedPercentNow, "availableNow": d.AvailableNow}
	if d.Forecast != "" {
		out["forecast"] = d.Forecast
		return out
	}
	out["changePerDay"], out["daysToFull"] = d.ChangePerDay, d.DaysToFull
	out["bytesPerDay"], out["availableBytes"], out["totalBytes"] = d.BytesPerDay, d.AvailableBytes, d.TotalBytes
	return out
}

func headline(points []StoredPoint) map[string]any {
	rows := []struct {
		label string
		f     func(HistoryPoint) *float64
	}{
		{"used", usedOf},
		{"available", func(p HistoryPoint) *float64 { return p.MemAvailable }},
		{"anonymous", func(p HistoryPoint) *float64 { return p.Anon }},
		{"allPods", func(p HistoryPoint) *float64 { return p.Pods }},
		{"systemdServicesTotal", func(p HistoryPoint) *float64 {
			if p.Units == nil {
				return nil
			}
			var s float64
			for _, u := range p.Units {
				s += u.Val
			}
			return &s
		}},
	}
	out := map[string]any{}
	for _, r := range rows {
		var xs []float64
		for _, p := range points {
			if v := r.f(p.Point); v != nil {
				xs = append(xs, *v)
			}
		}
		if len(xs) < 2 {
			continue
		}
		a, b := edges(xs)
		out[r.label] = map[string]any{"start": Mi(a), "end": Mi(b), "min": Mi(slices.Min(xs)), "max": Mi(slices.Max(xs)), "change": SignedMi(b - a)}
	}
	return out
}

func sampleRows(points []StoredPoint) []any {
	var out []any
	for _, i := range sampleIdx(len(points), samples) {
		p := points[i]
		s := map[string]any{"at": jsstr.ISOString(p.At)}
		if u := usedOf(p.Point); u != nil {
			s["used"] = Mi(*u)
		}
		if p.Point.MemAvailable != nil {
			s["available"] = Mi(*p.Point.MemAvailable)
		}
		if p.Point.Pods != nil {
			s["allPods"] = Mi(*p.Point.Pods)
		}
		out = append(out, s)
	}
	return out
}

func gapsOf(points []StoredPoint) []string {
	var gaps []string
	for i := 1; i < len(points); i++ {
		s := float64(points[i].At.UnixMilli()-points[i-1].At.UnixMilli()) / 1000
		if s > gapSeconds {
			gaps = append(gaps, fmt.Sprintf("%s → %s (%s min)", jsstr.ISOString(points[i-1].At), jsstr.ISOString(points[i].At), Num(JSRound(s/60))))
		}
	}
	return gaps[max(0, len(gaps)-5):]
}

func moved(g []Growth) any {
	if len(g) == 0 {
		return "none moved by 10Mi or more"
	}
	return g
}

// SummarizeHistory is what the model reads from a host's history: shape, movers, disk forecast and
// the gaps in it (TS summarizeHistory).
func SummarizeHistory(node string, points []StoredPoint, hours int) map[string]any {
	out := map[string]any{"node": node, "windowHours": hours, "points": len(points)}
	if len(points) == 0 {
		out["note"] = fmt.Sprintf("no history in the last %d h — the host's agent reported nothing, or history began after that (points are kept 7 days from the B1 rollout on)", hours)
		return out
	}
	first, last := points[0], points[len(points)-1]
	out["from"], out["to"] = jsstr.ISOString(first.At), jsstr.ISOString(last.At)
	cover := float64(last.At.UnixMilli()-first.At.UnixMilli()) / 3600_000
	if cover < float64(hours)*0.9 {
		out["coverage"] = fmt.Sprintf("history covers only the last %s h of the %d h asked", Num(JSRound(cover*10)/10), hours)
	}
	if h := headline(points); len(h) > 0 {
		out["memory"] = h
	}
	var low *StoredPoint
	for i := range points {
		if m := points[i].Point.MemAvailable; m != nil && (low == nil || *m < *low.Point.MemAvailable) {
			low = &points[i]
		}
	}
	if low != nil {
		out["lowestAvailable"] = map[string]any{"at": jsstr.ISOString(low.At), "available": Mi(*low.Point.MemAvailable)}
	}
	out["samples"] = sampleRows(points)
	out["systemdServicesThatMoved"] = moved(Movers(points, func(p HistoryPoint) []Named { return p.Units }, false, 8))
	out["processesThatMoved"] = moved(Movers(points, func(p HistoryPoint) []Named { return p.Procs }, true, 10))
	if d := DiskTrendOf(points); d != nil {
		out["rootDisk"] = d.Map()
	}
	if g := gapsOf(points); len(g) > 0 {
		out["gaps"] = g
	}
	out["notes"] = []string{
		"start/end average the first and last three points; change = end - start. A mover is a unit or process whose change is 10Mi or more",
		"processes are only the largest by RSS in each snapshot: seenInPoints below the total means it was outside that list in the other points — not that it was not running",
		"systemd service memory and allPods are cgroup memory and include page cache; anonymous is what cannot be reclaimed",
		"a gap means the host or its devops-vm-agent stopped reporting for that long",
	}
	return out
}
