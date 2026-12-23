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
