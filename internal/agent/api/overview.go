package api

import (
	"context"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/overview"
)

// overviewTTL is how long one range's answer is reused: the page asks on every visit and nine statements back it.
const overviewTTL = 60 * time.Second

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
	o, err := h.overCache.get(ctx, r, func(ctx context.Context) (overview.Overview, error) { return h.d.Overview.Load(ctx, r) })
	if err != nil {
		return nil, h.unavailable(ctx, "read overview", err)
	}
	out := gen.Overview{Range: gen.OverviewRange(o.Range), Bucket: gen.OverviewBucket(o.Bucket), Total: o.Total, Resolved: o.Resolved,
		MttrMs: o.MTTRMs, Series: make([]gen.SeriesPoint, 0, len(o.Series)), Severity: make([]gen.SeverityCount, 0, len(o.Severity)),
		Recurring: make([]gen.RecurringAlert, 0, len(o.Recurring))}
	out.Remediations.Succeeded, out.Remediations.Failed = o.Remediations.Succeeded, o.Remediations.Failed
	out.Verdicts.Recovered, out.Verdicts.Unchanged, out.Verdicts.Worse = o.Verdicts.Recovered, o.Verdicts.Unchanged, o.Verdicts.Worse
	out.Verdicts.Inconclusive, out.Verdicts.Pending = o.Verdicts.Inconclusive, o.Verdicts.Pending
	out.Feedback.Total, out.Feedback.Resolved = o.Feedback.Total, o.Feedback.Resolved
	out.Previous.Total, out.Previous.Open, out.Previous.MttrMs, out.Previous.FeedbackTotal = o.Previous.Total, o.Previous.Open, o.Previous.MTTRMs, o.Previous.FeedbackTotal
	for _, p := range o.Series {
		out.Series = append(out.Series, gen.SeriesPoint{At: p.At, Count: p.Count})
	}
	for _, s := range o.Severity {
		out.Severity = append(out.Severity, gen.SeverityCount{Severity: s.Severity, Count: s.Count})
	}
	for _, c := range o.Recurring {
		out.Recurring = append(out.Recurring, gen.RecurringAlert{Alertname: c.Alertname, Namespace: c.Namespace, Count: c.Count, LastSeen: c.LastSeen})
	}
	t := o.Tokens
	out.Tokens = gen.TokenTotals{Calls: t.Calls, Input: t.Input, Output: t.Output, CacheRead: t.CacheRead, CacheCreation: t.CacheCreation,
		ByBackend: make([]gen.TokenLine, 0, len(t.ByBackend))}
	for _, l := range t.ByBackend {
		out.Tokens.ByBackend = append(out.Tokens.ByBackend, h.tokenLine(l))
	}
	return gen.GetOverview200JSONResponse(out), nil
}
