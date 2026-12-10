package intake

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/pkg/cache"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// barrierCache makes two replicas' first cache operations meet before either proceeds, so a claim
// built from a read and then a write is raced deterministically (both read "absent" first). With
// an atomic SET NX the two first operations ARE the claim: exactly one wins whatever the order.
type barrierCache struct {
	cache.Client
	mu      sync.Mutex
	arrived int
	gate    chan struct{}
	claims  atomic.Int32 // dedup claims taken: a successful SET NX, or any plain SET of a dedup key
}

func newBarrier(c cache.Client) *barrierCache {
	return &barrierCache{Client: c, gate: make(chan struct{})}
}

func (b *barrierCache) arrive() {
	b.mu.Lock()
	b.arrived++
	first := b.arrived <= 2
	if b.arrived == 2 {
		close(b.gate)
	}
	b.mu.Unlock()
	if first {
		<-b.gate
	}
}

func (b *barrierCache) SetNX(c context.Context, key, v string, ttl time.Duration) (bool, error) {
	b.arrive()
	ok, err := b.Client.SetNX(c, key, v, ttl)
	if ok {
		b.claims.Add(1)
	}
	return ok, err
}

func (b *barrierCache) Get(c context.Context, key string) (string, bool, error) {
	b.arrive()
	return b.Client.Get(c, key)
}

func (b *barrierCache) Exists(c context.Context, key string) (bool, error) {
	b.arrive()
	return b.Client.Exists(c, key)
}

func (b *barrierCache) Set(c context.Context, key, v string, ttl time.Duration) error {
	if strings.HasPrefix(key, "dedup:") {
		b.claims.Add(1)
	}
	return b.Client.Set(c, key, v, ttl)
}

// Review Focus 1, first half: one Alertmanager group reaching two replicas at the same moment is
// ONE dedup claim and ONE investigation; the other replica takes the TS duplicate path (a log line,
// no post, nothing registered).
func TestTwoReplicasOneClaim(t *testing.T) {
	mc, mr := miniCache(t)
	bc := newBarrier(mc)
	w := newWorld(t, withCache(bc))
	a, b := w.router(), w.router()
	var wg sync.WaitGroup
	for _, r := range []*Router{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.HandleAlert(ctx, payload(crash, "firing"))
		}()
	}
	wg.Wait()
	if n := bc.claims.Load(); n != 1 {
		t.Fatalf("dedup claims = %d, want 1", n)
	}
	jobs := append(w.invs[0].all(), w.invs[1].all()...)
	if len(jobs) != 1 {
		t.Fatalf("investigations = %d, want 1", len(jobs))
	}
	if posts := w.poster.Of(slackx.MethodPost); len(posts) != 2 {
		t.Fatalf("posts = %d: the thread and its notice once, nothing from the loser", len(posts))
	}
	var holders int
	for _, r := range []*Router{a, b} {
		if _, _, ok := r.Unstored().Find(IncidentKey(crash)); ok {
			holders++
		}
	}
	if holders != 1 || len(mr.Keys()) != 2 { // dedup:… and inflight:<thread>
		t.Fatalf("registered on %d replicas, keys = %v", holders, mr.Keys())
	}
}

func pending(t *testing.T, w *world, rs ...*Router) (owner *Router, thread string) {
	t.Helper()
	rs[0].HandleAlert(ctx, payload(crash, "firing"))
	for i, inv := range w.invs {
		if j := inv.all(); len(j) == 1 {
			return rs[i], j[0].ThreadTs
		}
	}
	t.Fatal("nobody investigates")
	return nil, ""
}

func closedPosts(w *world) []slackx.Call {
	var out []slackx.Call
	for _, p := range w.poster.Of(slackx.MethodPost) {
		if strings.HasPrefix(p.Text, "✅ *Alert resolved*") {
			out = append(out, p)
		}
	}
	return out
}

// Review Focus 1, second half: a resolve that beats the incident row is held and applied on store.
func TestResolveBeforeStoreClosesOnStore(t *testing.T) {
	t.Run("on the investigating replica", func(t *testing.T) {
		w := newWorld(t)
		a := w.router()
		_, ts := pending(t, w, a)
		a.HandleResolved(ctx, crash, resolvedItems())
		if len(closedPosts(w)) != 0 {
			t.Fatal("nothing to close yet: there is no row")
		}
		if a.Unstored().Held(ts) == nil {
			t.Fatal("the resolve must be held for the running investigation")
		}
		w.store.addRow(crash, ts) // the investigation stores its incident
		a.CloseIfResolvedEarly(ctx, ts, crash)
		got := closedPosts(w)
		if len(got) != 1 || got[0].ThreadTS != ts {
			t.Fatalf("closed = %+v", got)
		}
	})

	t.Run("held on another replica, handed off through inflight:", func(t *testing.T) {
		w := newWorld(t)
		a, b := w.router(), w.router()
		_, ts := pending(t, w, a)
		b.HandleResolved(ctx, crash, resolvedItems())
		if len(closedPosts(w)) != 0 || b.Unstored().Held(ts) != nil {
			t.Fatal("B holds nothing and posts nothing: A investigates")
		}
		if a.InFlight.ResolvedFor(ctx, ts) == nil {
			t.Fatal("the resolve must be in the inflight: mirror for A")
		}
		w.store.addRow(crash, ts)
		a.CloseIfResolvedEarly(ctx, ts, crash)
		if got := closedPosts(w); len(got) != 1 || got[0].ThreadTS != ts {
			t.Fatalf("closed = %+v", got)
		}
	})

	t.Run("the row lands while the resolve is handed over: the receiver closes it itself", func(t *testing.T) {
		w := newWorld(t)
		a, b := w.router(), w.router()
		_, ts := pending(t, w, a)
		w.store.afterFirst = func() { w.store.addRow(crash, ts) }
		b.HandleResolved(ctx, crash, resolvedItems())
		if got := closedPosts(w); len(got) != 1 || got[0].ThreadTS != ts {
			t.Fatalf("closed = %+v", got)
		}
		a.CloseIfResolvedEarly(ctx, ts, crash) // A's look finds the row already closed: no second post
		if len(closedPosts(w)) != 1 {
			t.Fatal("exactly one pod posts the check mark")
		}
	})

	t.Run("a group nobody is investigating is not held", func(t *testing.T) {
		w := newWorld(t)
		a, b := w.router(), w.router()
		a.HandleResolved(ctx, crash, resolvedItems())
		if len(a.Unstored().Snapshot()) != 0 || len(b.InFlight.Remote(ctx)) != 0 {
			t.Fatal("nothing may be held for a later firing")
		}
		// the later firing is investigated normally and its store is NOT closed by the old resolve
		a.HandleAlert(ctx, payload(crash, "firing"))
		ts := w.invs[0].all()[0].ThreadTs
		w.store.addRow(crash, ts)
		w.poster.Reset()
		a.CloseIfResolvedEarly(ctx, ts, crash)
		if len(w.poster.Calls()) != 0 {
			t.Fatal("the stale resolve closed a new incident")
		}
	})

	t.Run("another cluster's resolve is not held for this group", func(t *testing.T) {
		w := newWorld(t)
		a := w.router()
		_, ts := pending(t, w, a)
		stg := map[string]string{"alertname": crash["alertname"], "namespace": "kube-system", "cluster": "stg"}
		a.HandleResolved(ctx, stg, resolvedItems())
		if a.Unstored().Held(ts) != nil || a.InFlight.ResolvedFor(ctx, ts) != nil {
			t.Fatal("a stg resolve held for a dev investigation")
		}
	})
}
