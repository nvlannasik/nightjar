package alerts

import (
	"testing"
	"time"
)

func TestDedupFallbackClaimsOnceAndOrderDoesNotMatter(t *testing.T) {
	d := NewDedup(nil)
	if !d.ShouldProcess(ctx, map[string]string{"a": "1", "b": "2"}) {
		t.Fatal("first sighting processes")
	}
	if d.ShouldProcess(ctx, map[string]string{"b": "2", "a": "1"}) {
		t.Fatal("same alert, reordered, is a duplicate")
	}
	if !d.ShouldProcess(ctx, map[string]string{"alertname": "B"}) {
		t.Fatal("a different alert is independent")
	}
}

func TestDedupFallbackExpiryAndClear(t *testing.T) {
	d := NewDedup(nil)
	now := time.Unix(1000, 0)
	d.now = func() time.Time { return now }
	l := map[string]string{"alertname": "H"}
	if !d.ShouldProcessTTL(ctx, l, time.Millisecond) || d.ShouldProcessTTL(ctx, l, time.Millisecond) {
		t.Fatal("claim then suppress")
	}
	now = now.Add(5 * time.Millisecond)
	if !d.ShouldProcessTTL(ctx, l, time.Millisecond) {
		t.Fatal("a lapsed claim processes again")
	}
	d.Clear(ctx, l)
	if !d.ShouldProcess(ctx, l) {
		t.Fatal("clear releases the claim")
	}
}

func TestDedupValkeyKeyAndTTLAreTheTSOnes(t *testing.T) {
	c, mr := setup(t)
	d := NewDedup(c)
	l := map[string]string{"namespace": "payment", "alertname": "OOMKilled"}
	if !d.ShouldProcess(ctx, l) || d.ShouldProcess(ctx, l) {
		t.Fatal("SET NX: first wins, second is a duplicate")
	}
	const key = "dedup:alertname=OOMKilled,namespace=payment"
	if !mr.Exists(key) || mr.TTL(key) != 12*time.Hour {
		t.Fatalf("key %v ttl %v", mr.Exists(key), mr.TTL(key))
	}
	d.Clear(ctx, l)
	if mr.Exists(key) {
		t.Fatal("clear deletes the key")
	}
	if !d.ShouldProcess(ctx, l) {
		t.Fatal("re-fire processes")
	}
}

func TestDedupTwoReplicasOneClaim(t *testing.T) {
	c, _ := setup(t)
	a, b := NewDedup(c), NewDedup(c)
	l := map[string]string{"alertname": "X"}
	if a.ShouldProcess(ctx, l) == b.ShouldProcess(ctx, l) {
		t.Fatal("exactly one replica wins")
	}
}

// Task 4 carry: a Valkey error falls back to this pod's own claim, so a long outage processes a group
// once, not at every Alertmanager repeat.
func TestDedupFallsBackToOwnMapWhenValkeyErrors(t *testing.T) {
	c, mr := setup(t)
	d := NewDedup(c)
	mr.Close()
	l := map[string]string{"alertname": "X"}
	if !d.ShouldProcess(ctx, l) {
		t.Fatal("an unreachable Valkey must never drop the first alert")
	}
	if d.ShouldProcess(ctx, l) {
		t.Fatal("the repeat during the outage must be suppressed by the per-pod claim")
	}
	d.Clear(ctx, l)
	if !d.ShouldProcess(ctx, l) {
		t.Fatal("a resolve still releases the fallback claim")
	}
}
