// Package alerts holds what alert investigations share across agent replicas through Valkey:
// the in-flight registry (a mirror for the other pods; the investigating pod's own map stays the
// source of truth) and the resume queue. Every call fails open: no Valkey, or an error, is the
// old single-pod behaviour and an alert is never lost to it.
package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/pkg/cache"
)

const (
	inflightPrefix = "inflight"
	// InFlightTTL outlives INVESTIGATION_TIMEOUT_SECONDS (300) plus the store.
	InFlightTTL = 15 * time.Minute
)

// InFlightEntry is what another replica needs: correlation's candidate fields and the resolve
// held for it. JSON field names and omission match the TS InFlightEntry.
type InFlightEntry struct {
	Key       string   `json:"key"`
	Channel   string   `json:"channel,omitempty"`
	Namespace string   `json:"namespace,omitempty"`
	Subjects  []string `json:"subjects,omitempty"`
	StartedAt int64    `json:"startedAt,omitempty"`
	Alertname string   `json:"alertname,omitempty"`
	Cluster   string   `json:"cluster,omitempty"`
	Keys      []string `json:"keys,omitempty"`
	// Resolved is a raw JSON array of the resolved alerts; nil = none. Last: TS spreads it on.
	Resolved json.RawMessage `json:"resolved,omitempty"`
}

// InFlight mirrors running investigations to Valkey. A nil cache makes every call a no-op.
type InFlight struct{ c cache.Client }

func NewInFlight(c cache.Client) *InFlight { return &InFlight{c} }

func inflightKey(threadTs string) string { return inflightPrefix + ":" + threadTs }

// marshal is JSON.stringify's output: no HTML escaping.
func marshal(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

func (f *InFlight) Publish(ctx context.Context, threadTs string, e InFlightEntry) {
	if f.c == nil {
		return
	}
	s, err := marshal(e)
	if err == nil {
		err = f.c.Set(ctx, inflightKey(threadTs), s, InFlightTTL)
	}
	f.warn("publish", err)
}

func (f *InFlight) Remove(ctx context.Context, threadTs string) {
	if f.c == nil {
		return
	}
	_, err := f.c.Del(ctx, inflightKey(threadTs))
	f.warn("remove", err)
}

// Remote returns every entry in Valkey, this pod's own included (the caller drops those it holds).
func (f *InFlight) Remote(ctx context.Context) map[string]InFlightEntry {
	out := map[string]InFlightEntry{}
	if f.c == nil {
		return out
	}
	keys, err := scanKeys(ctx, f.c, inflightPrefix)
	if err != nil || len(keys) == 0 {
		f.warn("remote", err)
		return out
	}
	vals, found, err := f.c.MGet(ctx, keys...)
	if err != nil {
		f.warn("remote", err)
		return map[string]InFlightEntry{}
	}
	for i, k := range keys {
		var e InFlightEntry
		if !found[i] || json.Unmarshal([]byte(vals[i]), &e) != nil {
			continue // expired between SCAN and MGET, or a value this module never wrote
		}
		out[strings.TrimPrefix(k, inflightPrefix+":")] = e
	}
	return out
}

// MarkResolved holds resolved (a JSON array) for the investigation of alert key and returns its
// thread, or "" when nobody is investigating it.
func (f *InFlight) MarkResolved(ctx context.Context, key string, resolved json.RawMessage) string {
	for ts, e := range f.Remote(ctx) {
		if e.Key != key {
			continue
		}
		e.Resolved = resolved
		s, err := marshal(e)
		ok := false
		if err == nil {
			ok, err = f.c.SetKeepTTL(ctx, inflightKey(ts), s)
		}
		if err != nil {
			f.warn("markResolved", err)
		}
		if !ok { // gone since Remote(): nobody is investigating it any more
			return ""
		}
		return ts
	}
	return ""
}

// ResolvedFor is a resolve another replica held for this thread's investigation, nil if none.
func (f *InFlight) ResolvedFor(ctx context.Context, threadTs string) json.RawMessage {
	if f.c == nil {
		return nil
	}
	v, ok, err := f.c.Get(ctx, inflightKey(threadTs))
	var e InFlightEntry
	if err == nil && ok {
		err = json.Unmarshal([]byte(v), &e)
	}
	f.warn("resolvedFor", err)
	return e.Resolved
}

func (f *InFlight) warn(op string, err error) {
	if err != nil {
		slog.Warn("[inflight] "+op+" failed — this pod sees only its own investigations", "error", err)
	}
}

// scanKeys walks SCAN MATCH prefix:* to the end.
func scanKeys(ctx context.Context, c cache.Client, prefix string) ([]string, error) {
	var keys []string
	var cursor uint64
	for {
		next, batch, err := c.Scan(ctx, cursor, prefix+":*", 100)
		if err != nil {
			return nil, err
		}
		keys = append(keys, batch...)
		if cursor = next; cursor == 0 {
			return keys, nil
		}
	}
}
