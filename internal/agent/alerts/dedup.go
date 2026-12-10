package alerts

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/pkg/cache"
)

// DedupTTL is 12 h, deliberately not Alertmanager's repeat_interval: a group still firing when the
// claim lapses reaches the alert path again, where it is noted in the open incident's thread.
const DedupTTL = 12 * time.Hour

const dedupPrefix = "dedup"

// Dedup is the alert claim: atomic across replicas through Valkey SET NX, a per-pod map when there is
// no Valkey. A Valkey error falls back to the per-pod map: at worst one duplicate per replica, never one per repeat.
type Dedup struct {
	c    cache.Client
	now  func() time.Time
	mu   sync.Mutex
	seen map[string]time.Time // fingerprint -> expiry (the no-Valkey fallback)
}

func NewDedup(c cache.Client) *Dedup {
	return &Dedup{c: c, now: time.Now, seen: map[string]time.Time{}}
}

// fingerprint is the labels as sorted k=v pairs joined by ",": the TS key, so a rollback shares claims.
func fingerprint(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys) // label names are ASCII, so byte order is JS's UTF-16 order
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + labels[k]
	}
	return strings.Join(parts, ",")
}

// ShouldProcess claims the alert for DedupTTL: true means this caller investigates it.
func (d *Dedup) ShouldProcess(ctx context.Context, labels map[string]string) bool {
	return d.ShouldProcessTTL(ctx, labels, DedupTTL)
}

func (d *Dedup) ShouldProcessTTL(ctx context.Context, labels map[string]string, ttl time.Duration) bool {
	fp := fingerprint(labels)
	if d.c != nil {
		ok, err := d.c.SetNX(ctx, dedupPrefix+":"+fp, "1", ttl)
		if err == nil {
			return ok
		}
		// A Valkey error falls back to this pod's own map, never to "process it": a long outage
		// would otherwise re-investigate every group at every Alertmanager repeat.
		slog.WarnContext(ctx, "dedup claim failed, using this pod's own claim", "err", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	if exp, ok := d.seen[fp]; ok && now.Before(exp) {
		return false
	}
	d.seen[fp] = now.Add(ttl)
	for k, exp := range d.seen {
		if !now.Before(exp) {
			delete(d.seen, k)
		}
	}
	return true
}

// Clear releases the claim, so the next firing of a resolved alert gets a fresh investigation.
func (d *Dedup) Clear(ctx context.Context, labels map[string]string) {
	fp := fingerprint(labels)
	if d.c != nil {
		if _, err := d.c.Del(ctx, dedupPrefix+":"+fp); err != nil {
			slog.WarnContext(ctx, "dedup release failed", "err", err)
		}
	}
	d.mu.Lock()
	delete(d.seen, fp)
	d.mu.Unlock()
}
