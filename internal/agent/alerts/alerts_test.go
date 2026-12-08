package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/nvlannasik/nightjar/pkg/cache"
)

var ctx = context.Background()

// Golden strings: JSON.stringify of the same values in the TS code (scratch tsx script).
const (
	goldenEntry    = `{"key":"A\u0000ns","channel":"C1","namespace":"ns","subjects":["svc"],"startedAt":1,"alertname":"A","cluster":"dev","keys":["node:w1"]}`
	goldenResolved = `{"key":"A\u0000ns","channel":"C1","namespace":"ns","subjects":["svc"],"startedAt":1,"alertname":"A","cluster":"dev","keys":["node:w1"],"resolved":[{"endsAt":"x"}]}`
	goldenJob      = `{"channel":"C1","threadTs":"333.3","issueText":"alert <x> & text","labels":{"alertname":"A","namespace":"ns"},"delegation":"","alertSeverity":"critical","changeScope":{"alertAt":"2026-11-30T02:50:00.000Z","subjects":[],"serviceSubjects":[]},"noticeTs":"333.4","running":` + goldenEntry + `,"cutAt":1}`
)

var entry = InFlightEntry{Key: "A\x00ns", Channel: "C1", Namespace: "ns", Subjects: []string{"svc"}, StartedAt: 1, Alertname: "A", Cluster: "dev", Keys: []string{"node:w1"}}

func setup(t *testing.T) (cache.Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	port, _ := strconv.Atoi(mr.Port())
	c, err := cache.New(ctx, cache.Config{Host: mr.Host(), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, mr
}

func TestPublishedEntryVisibleToOtherReplicaAndGoneOnRemove(t *testing.T) {
	c, mr := setup(t)
	a, b := NewInFlight(c), NewInFlight(c)
	a.Publish(ctx, "111.1", entry)
	if got, _ := mr.Get("inflight:111.1"); got != goldenEntry {
		t.Fatalf("stored JSON = %s", got)
	}
	r := b.Remote(ctx)
	if len(r) != 1 || r["111.1"].Key != entry.Key || r["111.1"].Cluster != "dev" {
		t.Fatalf("remote = %+v", r)
	}
	a.Remove(ctx, "111.1")
	if len(b.Remote(ctx)) != 0 {
		t.Fatal("entry should be gone")
	}
}

func TestEntryTTLOutlivesInvestigation(t *testing.T) {
	c, mr := setup(t)
	NewInFlight(c).Publish(ctx, "111.1", entry)
	if ttl := mr.TTL("inflight:111.1"); ttl != 900*time.Second {
		t.Fatalf("ttl %v", ttl)
	}
}

func TestMarkResolvedHandsToSameKeyOnly(t *testing.T) {
	c, mr := setup(t)
	a, b := NewInFlight(c), NewInFlight(c)
	a.Publish(ctx, "111.1", entry)
	other := entry
	other.Key = "B\x00ns"
	a.Publish(ctx, "222.2", other)
	mr.FastForward(100 * time.Second)
	if ts := b.MarkResolved(ctx, entry.Key, json.RawMessage(`[{"endsAt":"x"}]`)); ts != "111.1" {
		t.Fatalf("thread %q", ts)
	}
	if got, _ := mr.Get("inflight:111.1"); got != goldenResolved {
		t.Fatalf("stored JSON = %s", got)
	}
	if ttl := mr.TTL("inflight:111.1"); ttl != 800*time.Second { // KEEPTTL: not refreshed
		t.Fatalf("ttl %v, want 800s kept", ttl)
	}
	if got := string(a.ResolvedFor(ctx, "111.1")); got != `[{"endsAt":"x"}]` {
		t.Fatalf("resolvedFor %s", got)
	}
	if a.ResolvedFor(ctx, "222.2") != nil {
		t.Fatal("222.2 has no resolve")
	}
	if ts := b.MarkResolved(ctx, "C\x00ns", nil); ts != "" {
		t.Fatalf("nobody investigates C, got %q", ts)
	}
}

func TestNoCacheEveryCallIsNoop(t *testing.T) {
	r := NewInFlight(nil)
	r.Publish(ctx, "111.1", entry)
	r.Remove(ctx, "111.1")
	if len(r.Remote(ctx)) != 0 || r.MarkResolved(ctx, entry.Key, nil) != "" || r.ResolvedFor(ctx, "111.1") != nil {
		t.Fatal("expected no-ops")
	}
	q := NewResumeQueue(nil)
	if q.Save(ctx, job()) || len(q.Claim(ctx)) != 0 {
		t.Fatal("nothing is kept without a cache")
	}
}

// brokenCache fails every call, like ECONNREFUSED.
type brokenCache struct{ cache.Client }

var errBoom = errors.New("ECONNREFUSED")

func (brokenCache) Set(context.Context, string, string, time.Duration) error { return errBoom }
func (brokenCache) SetKeepTTL(context.Context, string, string) (bool, error) { return false, errBoom }
func (brokenCache) Get(context.Context, string) (string, bool, error)        { return "", false, errBoom }
func (brokenCache) Del(context.Context, ...string) (int64, error)            { return 0, errBoom }
func (brokenCache) Scan(context.Context, uint64, string, int64) (uint64, []string, error) {
	return 0, nil, errBoom
}

func TestFailingCacheFailsOpen(t *testing.T) {
	r := NewInFlight(brokenCache{})
	r.Publish(ctx, "111.1", entry)
	r.Remove(ctx, "111.1")
	if len(r.Remote(ctx)) != 0 || r.MarkResolved(ctx, entry.Key, nil) != "" || r.ResolvedFor(ctx, "111.1") != nil {
		t.Fatal("expected nothing found")
	}
	q := NewResumeQueue(brokenCache{})
	if q.Save(ctx, job()) || len(q.Claim(ctx)) != 0 {
		t.Fatal("expected nothing kept")
	}
}

func job() ResumeJob {
	sev := "critical"
	return ResumeJob{Channel: "C1", ThreadTs: "333.3", IssueText: "alert <x> & text", Labels: map[string]string{"alertname": "A", "namespace": "ns"},
		AlertSeverity: &sev, ChangeScope: ChangeScope{AlertAt: "2026-11-30T02:50:00.000Z"}, NoticeTs: "333.4", Running: entry, CutAt: 1}
}

func TestCutInvestigationKeptAndClaimedByExactlyOne(t *testing.T) {
	c, mr := setup(t)
	if !NewResumeQueue(c).Save(ctx, job()) {
		t.Fatal("save")
	}
	if got, _ := mr.Get("resume:333.3"); got != goldenJob {
		t.Fatalf("stored JSON = %s", got)
	}
	if ttl := mr.TTL("resume:333.3"); ttl != 30*time.Minute {
		t.Fatalf("ttl %v", ttl)
	}
	var mu sync.Mutex
	var all []ResumeJob
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := NewResumeQueue(c).Claim(ctx)
			mu.Lock()
			all = append(all, got...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(all) != 1 || all[0].ThreadTs != "333.3" || all[0].Running.Key != entry.Key || *all[0].AlertSeverity != "critical" {
		t.Fatalf("claimed %+v", all)
	}
	if len(NewResumeQueue(c).Claim(ctx)) != 0 {
		t.Fatal("job should be gone")
	}
}

func TestClaimDropsUnreadableJob(t *testing.T) {
	c, mr := setup(t)
	_ = mr.Set("resume:9.9", "not json")
	if len(NewResumeQueue(c).Claim(ctx)) != 0 || mr.Exists("resume:9.9") {
		t.Fatal("unreadable job should be deleted and not returned")
	}
}

func TestMarkResolvedKeyGoneBetweenScanAndSet(t *testing.T) {
	c, mr := setup(t)
	f := NewInFlight(c)
	f.Publish(ctx, "111.1", entry)
	g := &goneCache{Client: c, mr: mr}
	if ts := NewInFlight(g).MarkResolved(ctx, entry.Key, json.RawMessage(`[]`)); ts != "" {
		t.Fatalf("handed off a vanished entry to %q", ts)
	}
	if mr.Exists("inflight:111.1") || mr.TTL("inflight:111.1") == -1 {
		t.Fatal("a vanished entry must not be recreated")
	}
}

// goneCache deletes the key right after the first MGet, as an expiry would.
type goneCache struct {
	cache.Client
	mr *miniredis.Miniredis
}

func (g *goneCache) MGet(ctx context.Context, keys ...string) ([]string, []bool, error) {
	v, f, err := g.Client.MGet(ctx, keys...)
	for _, k := range keys {
		g.mr.Del(k)
	}
	return v, f, err
}

func TestResumeNilLabelsStoredAsObject(t *testing.T) {
	c, mr := setup(t)
	j := job()
	j.Labels = nil
	NewResumeQueue(c).Save(ctx, j)
	got, _ := mr.Get("resume:333.3")
	if !strings.Contains(got, `"labels":{}`) || !strings.Contains(got, `"subjects":[]`) {
		t.Fatalf("stored JSON = %s", got)
	}
}
