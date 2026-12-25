package api

import (
	"context"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/overview"
)

// overviewTTL is how long one range's answer is reused: the page asks on every visit and nine statements back it.
const overviewTTL = 60 * time.Second

// maxZoneBytes is the contract's maxLength of tz; overviewEntries bounds the cache, since a reader chooses the zone.
const (
	maxZoneBytes    = 64
	overviewEntries = 32
)

type overviewKey struct {
	r    overview.Range
	zone string
}

// zoneOf is the reader's zone: none or "" is UTC. Local would be the server's, and a name the tz database does not
// know (or one past the contract's length) is the reader's mistake.
func zoneOf(tz *string) (*time.Location, error) {
	if tz == nil || *tz == "" {
		return time.UTC, nil
	}
	if len(*tz) > maxZoneBytes || *tz == "Local" {
		return nil, errInvalidFilter
	}
	loc, err := time.LoadLocation(*tz)
	if err != nil {
		return nil, errInvalidFilter
	}
	return loc, nil
}

// seriesPoint is a bucket with its tokens priced: the sum of the backends that have a price, none when none has.
func (h *handlers) seriesPoint(p overview.Point) gen.SeriesPoint {
	out := gen.SeriesPoint{At: p.At, Count: p.Count, Critical: p.Critical, Warning: p.Warning, Lower: p.Lower, Resolved: p.Resolved,
		MttrMs: p.MTTRMs, Checked: p.Checked, Held: p.Held, Tokens: p.Tokens}
	var sum float64
	priced := false
	for _, b := range p.Backends {
		if pr, ok := h.d.Prices[b.Backend]; ok {
			if c, ok := llm.CostUSD(&pr, int(b.Input), int(b.Output), int(b.CacheRead)); ok {
				sum, priced = sum+c, true
			}
		}
	}
	if priced {
		out.CostUsd = &sum
	}
	return out
}

// GetOverview answers one window of the Overview page. The answer is the same for every reader, so it is cached
// per range (three keys at most: the range is validated before it is one).
func (h *handlers) GetOverview(ctx context.Context, req gen.GetOverviewRequestObject) (gen.GetOverviewResponseObject, error) {
	r := overview.R30d
	if p := req.Params.Range; p != nil {
		if !p.Valid() {
			return nil, errInvalidFilter
		}
		r = overview.Range(*p)
	}
	loc, err := zoneOf(req.Params.Tz)
	if err != nil {
		return nil, err
	}
	key := overviewKey{r: r}
	if r.Bucket() == "day" { // the hour buckets are UTC hours: one answer for every zone
		key.zone = loc.String()
	}
	o, err := h.overCache.get(ctx, key, func(ctx context.Context) (overview.Overview, error) { return h.d.Overview.Load(ctx, r, loc) })
	if err != nil {
		return nil, h.unavailable(ctx, "read overview", err)
	}
	out := gen.Overview{Range: gen.OverviewRange(o.Range), Bucket: gen.OverviewBucket(o.Bucket), Total: o.Total, Resolved: o.Resolved,
		MttrMs: o.MTTRMs, Series: make([]gen.SeriesPoint, 0, len(o.Series)), Severity: make([]gen.SeverityCount, 0, len(o.Severity)),
		Recurring: make([]gen.RecurringAlert, 0, len(o.Recurring)), Causes: make([]gen.CauseCount, 0, len(o.Causes)), WithoutCause: o.WithoutCause}
	out.Remediations.Succeeded, out.Remediations.Failed = o.Remediations.Succeeded, o.Remediations.Failed
	out.Verdicts.Recovered, out.Verdicts.Unchanged, out.Verdicts.Worse = o.Verdicts.Recovered, o.Verdicts.Unchanged, o.Verdicts.Worse
	out.Verdicts.Inconclusive, out.Verdicts.Pending = o.Verdicts.Inconclusive, o.Verdicts.Pending
	out.Feedback.Total, out.Feedback.Resolved = o.Feedback.Total, o.Feedback.Resolved
	out.Previous.Total, out.Previous.Open, out.Previous.MttrMs, out.Previous.FeedbackTotal = o.Previous.Total, o.Previous.Open, o.Previous.MTTRMs, o.Previous.FeedbackTotal
	for _, p := range o.Series {
		out.Series = append(out.Series, h.seriesPoint(p))
	}
	for _, s := range o.Severity {
		out.Severity = append(out.Severity, gen.SeverityCount{Severity: s.Severity, Count: s.Count})
	}
	for _, c := range o.Recurring {
		out.Recurring = append(out.Recurring, gen.RecurringAlert{Alertname: c.Alertname, Namespace: c.Namespace, Count: c.Count, LastSeen: c.LastSeen})
	}
	for _, c := range o.Causes {
		out.Causes = append(out.Causes, gen.CauseCount{Id: c.ID, Label: c.Label, Incidents: c.Incidents, Alerts: c.Alerts, LastSeen: c.LastSeen})
	}
	t := o.Tokens
	out.Tokens = gen.TokenTotals{Calls: t.Calls, Input: t.Input, Output: t.Output, CacheRead: t.CacheRead, CacheCreation: t.CacheCreation,
		ByBackend: make([]gen.TokenLine, 0, len(t.ByBackend))}
	for _, l := range t.ByBackend {
		out.Tokens.ByBackend = append(out.Tokens.ByBackend, h.tokenLine(l))
	}
	return gen.GetOverview200JSONResponse(out), nil
}
