// Package vm is the host-agent domain: host history and its summary, control-plane balance, journal
// helpers and snapshot shaping (TS agent/vm). The digest builds on it; it never imports the digest.
package vm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"time"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

const (
	Mib       = 1048576.0
	DayMS     = 86_400_000.0
	minGrowth = 10 * Mib
	edge      = 3
)

// JSRound is Math.round: halves go up (Go's math.Round sends -0.5 away from zero).
func JSRound(x float64) float64 { return math.Floor(x + 0.5) }

// Mi is bytes as "<n>Mi" (Math.round).
func Mi(b float64) string { return Num(JSRound(b/Mib)) + "Mi" }

// SignedMi is a change in bytes as "+<n>Mi" or "-<n>Mi".
func SignedMi(b float64) string {
	sign := "+"
	if b < 0 {
		sign = "-"
	}
	return sign + Num(JSRound(math.Abs(b)/Mib)) + "Mi"
}

// Num is a number as JS writes it.
func Num(f float64) string { return jsstr.NumberString(f) }

// Named is one key of a per-unit or per-process map. A slice, not a map: JS objects keep insertion
// order and the movers' tie-break reads it.
type Named struct {
	Key string  `json:"key"`
	Val float64 `json:"val"`
}

// NamedMap is a JSON object read in key order.
type NamedMap []Named

// UnmarshalJSON keeps the object's key order, as a JS object does.
func (m *NamedMap) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token() // the opening brace (or null)
	if err != nil {
		return err
	}
	*m = nil
	if tok != nil {
		*m = NamedMap{} // an empty object is not null: JS `units ?` is true for {}
	}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return err
		}
		var v float64
		if err := dec.Decode(&v); err != nil {
			return err
		}
		*m = append(*m, Named{k.(string), v})
	}
	return nil
}

// MarshalJSON writes the object in key order.
func (m NamedMap) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, kv := range m {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(kv.Key)
		v, err := json.Marshal(kv.Val)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// HistoryPoint is one stored host point, in bytes (TS agent/vm/history HistoryPoint, the fields the
// digest reads). A nil pointer is a field the point does not have.
type HistoryPoint struct {
	MemTotal      *float64 `json:"memTotal,omitempty"`
	MemAvailable  *float64 `json:"memAvailable,omitempty"`
	Anon          *float64 `json:"anon,omitempty"`
	Cache         *float64 `json:"cache,omitempty"`
	Pods          *float64 `json:"pods,omitempty"`
	Units         NamedMap `json:"units,omitempty"`
	Procs         NamedMap `json:"procs,omitempty"`
	DiskTotal     *float64 `json:"diskTotal,omitempty"`
	DiskAvailable *float64 `json:"diskAvailable,omitempty"`
	Load1         *float64 `json:"load1,omitempty"`
}

// StoredPoint is a point with its time.
type StoredPoint struct {
	At    time.Time    `json:"at"`
	Point HistoryPoint `json:"point"`
}

// Growth is a memory mover (TS Growth). ChangePercent is nil (JSON null) when the series started at 0.
type Growth struct {
	Name          string   `json:"name"`
	Where         string   `json:"where,omitempty"`
	Start         string   `json:"start"`
	End           string   `json:"end"`
	Peak          string   `json:"peak"`
	Change        string   `json:"change"`
	ChangePercent *float64 `json:"changePercent"`
	SeenInPoints  string   `json:"seenInPoints"`
}

func mean(xs []float64) float64 {
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

// Movers is TS Movers(): the keys whose edges (mean of the first and last three samples) moved at
// least 10Mi, largest change first, at most limit.
func Movers(points []StoredPoint, pick func(HistoryPoint) []Named, split bool, limit int) []Growth {
	var order []string
	series := map[string][]float64{}
	for _, p := range points {
		for _, kv := range pick(p.Point) {
			if _, ok := series[kv.Key]; !ok {
				order = append(order, kv.Key)
			}
			series[kv.Key] = append(series[kv.Key], kv.Val)
		}
	}
	type row struct {
		g   Growth
		abs float64
	}
	var out []row
	for _, key := range order {
		xs := series[key]
		if len(xs) < 2 {
			continue
		}
		k := int(math.Max(1, math.Min(edge, math.Floor(float64(len(xs))/3))))
		first, last := mean(xs[:k]), mean(xs[len(xs)-k:])
		d := last - first
		if math.Abs(d) < minGrowth {
			continue
		}
		g := Growth{Name: key, Start: Mi(first), End: Mi(last), Peak: Mi(slices.Max(xs)), Change: SignedMi(d),
			SeenInPoints: fmt.Sprintf("%d/%d", len(xs), len(points))}
		if first > 0 {
			pc := JSRound(d / first * 100)
			g.ChangePercent = &pc
		}
		if at := lastIndex(key, '@'); split && at > 0 {
			g.Name, g.Where = key[:at], key[at+1:]
		}
		out = append(out, row{g, math.Abs(d)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].abs > out[j].abs })
	if len(out) > limit {
		out = out[:limit]
	}
	gs := make([]Growth, len(out))
	for i, r := range out {
		gs[i] = r.g
	}
	return gs
}

func lastIndex(s string, c byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == c {
			return i
		}
	}
	return -1
}

// slope is the least-squares slope of y over t; ok is false with fewer than two distinct times.
func slope(t, y []float64) (float64, bool) {
	if len(t) < 2 {
		return 0, false
	}
	mt, my := mean(t), mean(y)
	var n, den float64
	for i := range t {
		n += float64((t[i] - mt) * (y[i] - my))
		den += float64((t[i] - mt) * (t[i] - mt))
	}
	if den == 0 {
		return 0, false
	}
	return n / den, true
}

// DiskTrend is the part of TS diskTrend the digest reads. The Filling fields are set only when the
// disk is growing at a rate worth a forecast.
type DiskTrend struct {
	UsedPercentStart float64
	UsedPercentNow   float64
	AvailableNow     string
	Forecast         string // set when there is no rate to report
	Filling          bool
	DaysToFull       float64
	ChangePerDay     string
	BytesPerDay      float64
	AvailableBytes   float64
	TotalBytes       float64
}

// diskTrend: root disk usage now and, when it is filling, the days to full at the window's rate.
// Nil when no point has a disk.
func DiskTrendOf(points []StoredPoint) *DiskTrend {
	var t, y, tot []float64
	for _, p := range points {
		if p.Point.DiskTotal != nil && *p.Point.DiskTotal != 0 && p.Point.DiskAvailable != nil {
			t = append(t, float64(p.At.UnixMilli())/1000)
			y = append(y, *p.Point.DiskAvailable)
			tot = append(tot, *p.Point.DiskTotal)
		}
	}
	if len(t) == 0 {
		return nil
	}
	n := len(t) - 1
	out := &DiskTrend{UsedPercentStart: JSRound((1 - y[0]/tot[0]) * 100), UsedPercentNow: JSRound((1 - y[n]/tot[n]) * 100), AvailableNow: Mi(y[n])}
	s, ok := slope(t, y)
	switch {
	case !ok || t[n]-t[0] < 6*3600: // under 6 h of points a slope is a guess
		out.Forecast = "not enough history for a rate (under 6 h of points)"
		return out
	case s >= 0 || -s*86400 < 50*Mib:
		out.Forecast = "not filling — root disk usage is flat or falling over this window"
		return out
	}
	out.Filling = true
	out.ChangePerDay = SignedMi(s * 86400)
	out.DaysToFull = JSRound(y[n]/-s/86400*10) / 10
	out.BytesPerDay, out.AvailableBytes, out.TotalBytes = s*86400, y[n], tot[n]
	return out
}

var intPrefix = regexp.MustCompile(`^[` + jsstr.SpaceClass + `]*[+-]?\d+`)

// parseInt is JS ParseInt(s) for the digits-first strings the movers write ("+20Mi").
func ParseInt(s string) float64 {
	m := intPrefix.FindString(s)
	if m == "" {
		return math.NaN()
	}
	f, _ := jsstr.ToNumber(jsstr.Trim(m))
	return f
}
