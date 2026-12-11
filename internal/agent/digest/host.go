package digest

import (
	"fmt"
	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	lowAvailableRatio = 0.1
	diskFullPercent   = 85
	diskDaysWarn      = 14
	shrinkBytes       = 50 * vm.Mib
	shrinkLowRatio    = 0.2
	shrinkDaysWarn    = 14
)

// The kubelet's thresholds: DiskPressure at 90 %, unused images deleted from 85 %. Variables so that
// 1 - 90/100 is evaluated in float64 at run time, as JS does (a constant would fold to exactly 0.1).
var (
	nodePressurePercent = 90.0
	imageGCPercent      = 85
)

// LowestPoint is the lowest available memory seen in the last 24 h.
type LowestPoint struct {
	At        time.Time `json:"at"`
	Available float64   `json:"available"`
}

// Mover is the largest memory mover over 24 h.
type Mover struct {
	Name   string `json:"name"`
	Where  string `json:"where,omitempty"`
	Change string `json:"change"`
	End    string `json:"end"`
}

// DiskDigest is a host's root disk as the digest reports it.
type DiskDigest struct {
	UsedPercentNow float64  `json:"usedPercentNow"`
	DaysToFull     *float64 `json:"daysToFull,omitempty"`
	ChangePerDay   string   `json:"changePerDay,omitempty"`
	DaysToPressure *float64 `json:"daysToPressure,omitempty"`
}

// HostDigest is one host's digest from its last 7 days of points (TS HostDigest).
type HostDigest struct {
	Name         string       `json:"name"`
	CoverHours   float64      `json:"coverHours"`
	Total        *float64     `json:"total,omitempty"`
	AvailableNow *float64     `json:"availableNow,omitempty"`
	Lowest24h    *LowestPoint `json:"lowest24h,omitempty"`
	DailyLowest  []float64    `json:"dailyLowest"`
	TopMover     *Mover       `json:"topMover,omitempty"`
	Disk         *DiskDigest  `json:"disk,omitempty"`
	Kubernetes   bool         `json:"kubernetes,omitempty"`
	Attention    []string     `json:"attention"`
}

func f64(f float64) *float64 { return &f }

// BuildHost is TS hostDigest: points oldest first, now the digest's clock.
func BuildHost(name string, points []vm.StoredPoint, now time.Time, kubernetes bool) HostDigest {
	out := HostDigest{Name: name, DailyLowest: []float64{}, Attention: []string{}, Kubernetes: kubernetes}
	if len(points) == 0 {
		return out
	}
	last := points[len(points)-1]
	out.CoverHours = vm.JSRound(float64(last.At.Sub(points[0].At).Milliseconds())/3600_000*10) / 10
	out.Total, out.AvailableNow = last.Point.MemTotal, last.Point.MemAvailable
	nowMS := float64(now.UnixMilli())

	var day []vm.StoredPoint
	for _, p := range points {
		if float64(p.At.UnixMilli()) > nowMS-vm.DayMS {
			day = append(day, p)
		}
	}
	for _, p := range day {
		if a := p.Point.MemAvailable; a != nil && (out.Lowest24h == nil || *a < out.Lowest24h.Available) {
			out.Lowest24h = &LowestPoint{At: p.At, Available: *a}
		}
	}
	out.DailyLowest = dailyLowest(points, nowMS)
	out.TopMover = topMover(day)
	out.Disk = diskOf(points, kubernetes)
	out.attend(last.At, now)
	return out
}

// dailyLowest is the lowest available in each 24 h bucket counted back from now, oldest first.
func dailyLowest(points []vm.StoredPoint, nowMS float64) []float64 {
	buckets := map[int]float64{}
	for _, p := range points {
		if p.Point.MemAvailable == nil {
			continue
		}
		k := int(math.Floor((nowMS - float64(p.At.UnixMilli())) / vm.DayMS))
		if k < 0 || k > 6 {
			continue
		}
		if cur, ok := buckets[k]; !ok || *p.Point.MemAvailable < cur {
			buckets[k] = *p.Point.MemAvailable
		}
	}
	ks := make([]int, 0, len(buckets))
	for k := range buckets {
		ks = append(ks, k)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(ks)))
	out := make([]float64, len(ks))
	for i, k := range ks {
		out[i] = buckets[k]
	}
	return out
}

func topMover(day []vm.StoredPoint) *Mover {
	all := append(vm.Movers(day, func(p vm.HistoryPoint) []vm.Named { return p.Units }, false, 1),
		vm.Movers(day, func(p vm.HistoryPoint) []vm.Named { return p.Procs }, true, 1)...)
	sort.SliceStable(all, func(i, j int) bool {
		return math.Abs(vm.ParseInt(all[i].Change)) > math.Abs(vm.ParseInt(all[j].Change))
	})
	if len(all) == 0 {
		return nil
	}
	g := all[0]
	return &Mover{Name: g.Name, Where: g.Where, Change: g.Change, End: g.End}
}

func diskOf(points []vm.StoredPoint, kubernetes bool) *DiskDigest {
	d := vm.DiskTrendOf(points)
	if d == nil {
		return nil
	}
	out := &DiskDigest{UsedPercentNow: d.UsedPercentNow}
	if !d.Filling {
		return out
	}
	out.DaysToFull, out.ChangePerDay = f64(d.DaysToFull), d.ChangePerDay
	if kubernetes && d.BytesPerDay < 0 && d.TotalBytes > 0 {
		room := d.AvailableBytes - d.TotalBytes*(1-nodePressurePercent/100)
		out.DaysToPressure = f64(math.Max(0, vm.JSRound(room/-d.BytesPerDay*10)/10))
	}
	return out
}

func (h *HostDigest) attend(lastAt, now time.Time) {
	h.Attention = append(h.Attention, h.memoryAttention()...)
	h.Attention = append(h.Attention, h.diskAttention()...)
	if silent := now.Sub(lastAt).Milliseconds(); silent > 15*60_000 {
		h.Attention = append(h.Attention, fmt.Sprintf("no report for %s min", vm.Num(vm.JSRound(float64(silent)/60_000))))
	}
}

func (h *HostDigest) memoryAttention() []string {
	var out []string
	if h.Total != nil && *h.Total != 0 && h.AvailableNow != nil && *h.AvailableNow < *h.Total*lowAvailableRatio {
		out = append(out, fmt.Sprintf("only %s available now (%s%% of %s)", vm.Mi(*h.AvailableNow), vm.Num(vm.JSRound(*h.AvailableNow / *h.Total * 100)), vm.Mi(*h.Total)))
	}
	dl := h.DailyLowest
	if len(dl) < 3 || h.Total == nil || *h.Total == 0 {
		return out
	}
	first, lastLow := dl[0], dl[len(dl)-1]
	perDay := (first - lastLow) / float64(len(dl)-1)
	daysLeft := math.Inf(1)
	if perDay > 0 {
		daysLeft = lastLow / perDay
	}
	if first-lastLow >= shrinkBytes && (lastLow < *h.Total*shrinkLowRatio || daysLeft <= shrinkDaysWarn) {
		at := ""
		if !math.IsInf(daysLeft, 0) {
			at = fmt.Sprintf(" (~%s d to none at %s/day)", vm.Num(vm.JSRound(daysLeft)), vm.Mi(perDay))
		}
		parts := make([]string, len(dl))
		for i, v := range dl {
			parts[i] = vm.Mi(v)
		}
		out = append(out, "headroom shrinking — daily lowest available "+strings.Join(parts, " → ")+at)
	}
	return out
}

func (h *HostDigest) diskAttention() []string {
	d := h.Disk
	if d == nil {
		return nil
	}
	var out []string
	if d.UsedPercentNow >= diskFullPercent {
		out = append(out, fmt.Sprintf("root disk %s%% used", vm.Num(d.UsedPercentNow)))
	}
	switch {
	case h.Kubernetes:
		if d.DaysToPressure != nil && *d.DaysToPressure <= diskDaysWarn {
			out = append(out, fmt.Sprintf("root disk at %s/day reaches DiskPressure (%s %%) in ~%s days — if it is image pulls, the kubelet deletes unused images from %d %% and it stops there; logs or volumes it does not",
				d.ChangePerDay, vm.Num(nodePressurePercent), vm.Num(*d.DaysToPressure), imageGCPercent))
		}
	case d.DaysToFull != nil && *d.DaysToFull <= diskDaysWarn:
		out = append(out, fmt.Sprintf("root disk full in ~%s days at %s/day", vm.Num(*d.DaysToFull), d.ChangePerDay))
	}
	return out
}
