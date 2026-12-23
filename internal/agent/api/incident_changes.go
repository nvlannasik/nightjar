package api

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/pkg/redact"
)

const unreadTimeline = "the stored change timeline could not be read"

// changes maps the incident's stored `changes` jsonb, written by both agents, to the contract. NULL is null; a
// value that does not decode is shown as unread, never as "nothing changed".
func (h *handlers) changes(ctx context.Context, id int64, raw json.RawMessage) *gen.Changes {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	var t changes.ChangeTimeline
	if err := json.Unmarshal(raw, &t); err != nil {
		h.d.Log.WarnContext(ctx, "api: stored change timeline does not decode", "incident", id, "err", err)
		return &gen.Changes{Changes: []gen.ChangeEntry{}, Commits: []gen.Commit{}, Unread: []string{unreadTimeline}}
	}
	out := gen.Changes{Changes: make([]gen.ChangeEntry, 0, len(t.Changes)), Commits: make([]gen.Commit, 0, len(t.Commits)),
		Unread: make([]string, len(t.Unread))}
	for i, u := range t.Unread {
		out.Unread[i] = redact.URLs(u)
	}
	for _, c := range t.Changes {
		e := gen.ChangeEntry{At: c.At, Kind: c.Kind, Workload: c.Workload, Diff: make([]gen.FieldDiff, 0, len(c.Diff))}
		if c.Revision != "" {
			e.Revision = &c.Revision
		}
		for _, d := range c.Diff {
			e.Diff = append(e.Diff, gen.FieldDiff{Field: d.Field, From: redact.Field(d.Field, d.From), To: redact.Field(d.Field, d.To)})
		}
		out.Changes = append(out.Changes, e)
	}
	for _, c := range t.Commits {
		out.Commits = append(out.Commits, gen.Commit{Sha: c.SHA, At: c.At, Author: c.Author, Message: c.Message, Url: c.URL})
	}
	return &out
}

// paramsOf is a card's stored params as they may leave: the field values of a revert's applyExpect and of its
// changes pass through redact.Field, because a card stored before the rule can hold a secret's old value in clear.
// The stored map is not touched.
func paramsOf(p map[string]any) map[string]any {
	if p == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(p))
	for k, v := range p {
		out[k] = v
	}
	if e, ok := p["applyExpect"].(map[string]any); ok {
		out["applyExpect"] = map[string]any{"fields": fieldValues(e["fields"], "value")}
		for k, v := range e {
			if k != "fields" {
				out["applyExpect"].(map[string]any)[k] = v
			}
		}
	}
	if c, ok := p["changes"]; ok {
		out["changes"] = fieldValues(c, "from", "to")
	}
	return out
}

// fieldValues copies a list of {field, <keys>…} objects with each string under keys passed through redact.Field.
func fieldValues(list any, keys ...string) any {
	l, ok := list.([]any)
	if !ok {
		return list
	}
	out := make([]any, len(l))
	for i, e := range l {
		m, ok := e.(map[string]any)
		if !ok {
			out[i] = e
			continue
		}
		c := make(map[string]any, len(m))
		for k, v := range m {
			c[k] = v
		}
		field, _ := m["field"].(string)
		for _, k := range keys {
			if s, ok := m[k].(string); ok {
				c[k] = redact.Field(field, s)
			}
		}
		out[i] = c
	}
	return out
}
