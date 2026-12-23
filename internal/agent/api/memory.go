package api

import (
	"context"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
)

// maxKeyBytes is TS's 200-character bound on a key's name and namespace, in bytes.
const maxKeyBytes = 200

// ListMemoryKeys answers one page of the alert keys the agent remembers.
func (h *handlers) ListMemoryKeys(ctx context.Context, req gen.ListMemoryKeysRequestObject) (gen.ListMemoryKeysResponseObject, error) {
	ok := true
	f := incidents.KeyFilter{Page: 1, Alertname: text(req.Params.Alertname, &ok), Namespace: text(req.Params.Namespace, &ok)}
	if p := req.Params.Page; p != nil {
		if *p < 1 || *p > maxPage {
			ok = false
		}
		f.Page = *p
	}
	if !ok {
		return nil, errInvalidFilter
	}
	pg, err := h.d.Incidents.MemoryKeys(ctx, f)
	if err != nil {
		return nil, h.unavailable(ctx, "list memory keys", err)
	}
	items := make([]gen.MemoryKey, 0, len(pg.Rows))
	for _, r := range pg.Rows {
		items = append(items, gen.MemoryKey{Alertname: r.Alertname, Namespace: r.Namespace, Rcas: r.RCAs, Learned: r.Learned,
			Remediations: r.Remediations, Recovered: r.Recovered, Worse: r.Worse, LastSeen: r.LastSeen})
	}
	return gen.ListMemoryKeys200JSONResponse{Items: items, Total: pg.Total, HasMore: pg.HasMore}, nil
}

// keyText is a name or namespace of a key: UTF-8 without NUL, at most 200 bytes. A key's namespace is absent
// (the NULL key) or non-empty; an empty one is not a key.
func keyText(v string) bool {
	return v != "" && len(v) <= maxKeyBytes && utf8.ValidString(v) && plainText(v)
}

// GetMemoryKey answers one key's sources and the recall text the model would read for it. An absent ns is the
// NULL-namespace key, which is not "any namespace".
func (h *handlers) GetMemoryKey(ctx context.Context, req gen.GetMemoryKeyRequestObject) (gen.GetMemoryKeyResponseObject, error) {
	name, ns := req.Params.Name, req.Params.Ns
	if !keyText(name) || (ns != nil && !keyText(*ns)) {
		return nil, errInvalidFilter
	}
	d, err := h.d.Incidents.MemoryKey(ctx, name, ns)
	if err != nil {
		return nil, h.unavailable(ctx, "read memory key", err)
	}
	out := gen.GetMemoryKey200JSONResponse{Alertname: name, Namespace: ns, Recall: h.recall(ctx, name, ns),
		Learned: make([]gen.LearnedRow, 0, len(d.Learned)), Rcas: make([]gen.RcaRow, 0, len(d.RCAs)), Remediations: make([]gen.KeyRemediation, 0, len(d.Remediations))}
	var users []string
	for _, l := range d.Learned {
		if l.SlackUser != nil {
			users = append(users, *l.SlackUser)
		}
	}
	names := map[string]string{}
	if h.d.Names != nil && len(users) > 0 {
		names = h.d.Names.Names(ctx, users)
	}
	for _, l := range d.Learned {
		out.Learned = append(out.Learned, gen.LearnedRow{IncidentId: l.IncidentID, By: person(l.SlackUser, names), ConfirmedRootCause: l.ConfirmedRootCause,
			ActionTaken: l.ActionTaken, Outcome: l.Outcome, CreatedAt: l.CreatedAt})
	}
	for _, r := range d.RCAs {
		out.Rcas = append(out.Rcas, gen.RcaRow{IncidentId: r.IncidentID, CreatedAt: r.CreatedAt, Severity: r.Severity, Confidence: r.Confidence, RootCause: r.RootCause})
	}
	for _, r := range d.Remediations {
		out.Remediations = append(out.Remediations, gen.KeyRemediation{IncidentId: r.IncidentID, Summary: r.Summary, Status: r.Status, Verdict: r.Verdict, CreatedAt: r.CreatedAt})
	}
	return out, nil
}

// recall is the text the agent's own recall reads for the key, called with the labels an alert of that key
// carries (no namespace label at all for the NULL key). Nil says it could not be read, and the log says why.
func (h *handlers) recall(ctx context.Context, name string, ns *string) *gen.MemoryRecall {
	if h.d.Recall == nil {
		h.d.Log.WarnContext(ctx, "api: read recall", "err", "no recall reader")
		return nil
	}
	labels := map[string]string{"alertname": name}
	if ns != nil {
		labels["namespace"] = *ns
	}
	inc, rem, err := h.d.Recall(ctx, labels)
	if err != nil {
		h.d.Log.WarnContext(ctx, "api: read recall", "err", err)
		return nil
	}
	return &gen.MemoryRecall{Incidents: inc, Remediations: rem}
}
