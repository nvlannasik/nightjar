package watch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

var t0 = time.Date(2026, 11, 20, 21, 0, 0, 0, time.UTC)

func sp(s string) *string { return &s }

// fakeStore keeps claim state the way the SQL does (migrations 023).
type fakeStore struct {
	mu    sync.Mutex
	hosts map[string]*fakeHost
	order []string
}

type fakeHost struct {
	node, cluster *string
	lastSeen      time.Time
	silentSince   *time.Time
	channel, ts   *string
	snapshot      map[string]any
}

func newStore() *fakeStore { return &fakeStore{hosts: map[string]*fakeHost{}} }

func (f *fakeStore) add(name string, lastSeen time.Time, snap map[string]any) *fakeHost {
	h := &fakeHost{lastSeen: lastSeen, snapshot: snap}
	f.hosts[name] = h
	f.order = append(f.order, name)
	return h
}

func (f *fakeStore) Hosts(context.Context) ([]vm.VMHostRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []vm.VMHostRow
	for _, n := range f.order {
		h := f.hosts[n]
		out = append(out, vm.VMHostRow{HostPlace: vm.HostPlace{Cluster: h.cluster, Node: h.node}, Name: n,
			LastSeenSeconds: int(t0.Add(10 * time.Minute).Sub(h.lastSeen).Seconds()), Snapshot: h.snapshot})
	}
	return out, nil
}

func (f *fakeStore) ClaimSilent(_ context.Context, minutes int) ([]vm.SilentHost, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []vm.SilentHost
	for _, n := range f.order {
		h := f.hosts[n]
		if h.silentSince == nil && h.lastSeen.Before(t0.Add(10*time.Minute-time.Duration(minutes)*time.Minute)) {
			ls := h.lastSeen
			h.silentSince = &ls
			out = append(out, vm.SilentHost{Name: n, Node: h.node, Cluster: h.cluster, LastSeen: h.lastSeen, Snapshot: h.snapshot})
		}
	}
	return out, nil
}

func (f *fakeStore) UnclaimSilent(_ context.Context, names []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range names {
		if h := f.hosts[n]; h != nil && h.ts == nil {
			h.silentSince = nil
		}
	}
	return nil
}

func (f *fakeStore) SilenceAnnounced(_ context.Context, names []string, channel, ts string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range names {
		f.hosts[n].channel, f.hosts[n].ts = &channel, &ts
	}
	return nil
}

func (f *fakeStore) ClaimRecovered(context.Context) ([]vm.RecoveredHost, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []vm.RecoveredHost
	for _, n := range f.order {
		h := f.hosts[n]
		if h.silentSince != nil && h.lastSeen.After(*h.silentSince) {
			out = append(out, vm.RecoveredHost{Name: n, Node: h.node, Cluster: h.cluster, SilentSince: *h.silentSince, Channel: h.channel, TS: h.ts})
			h.silentSince, h.channel, h.ts = nil, nil, nil
		}
	}
	return out, nil
}

// fakePoster records posts; fail / boom control the next ones.
type fakePoster struct {
	mu    sync.Mutex
	posts []slackx.Message
	fail  int
	boom  int
}

func (p *fakePoster) Post(_ context.Context, m slackx.Message) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.boom > 0 {
		p.boom--
		panic("poster blew up")
	}
	if p.fail > 0 {
		p.fail--
		return "", errors.New("slack down")
	}
	p.posts = append(p.posts, m)
	return fmt.Sprintf("1700.%04d", len(p.posts)), nil
}

func master() map[string]any {
	return map[string]any{"units": []any{map[string]any{"unit": "etcd.service"}}}
}

func newWatch(s *fakeStore, p *fakePoster, now *time.Time) *Watch {
	return New(s, p, Config{Enabled: true, SilentMinutes: 5, AlertChannel: "C1", HasDB: true, Tokens: 1, Now: func() time.Time { return *now }})
}

func TestHostWatchClaimsOnceAndGivesBackOnFailedPost(t *testing.T) {
	ctx := context.Background()
	s := newStore()
	s.add("master1", t0.Add(10*time.Minute), master())
	s.add("master2", t0, master())
	s.add("worker1", t0.Add(10*time.Minute), nil)
	p := &fakePoster{}
	now := t0
	w := newWatch(s, p, &now) // started at t0
	now = t0.Add(10 * time.Minute)

	// A failed post gives the claim back...
	p.fail = 1
	r := w.Tick(ctx, now)
	if len(r.Silent) != 0 || len(p.posts) != 0 {
		t.Fatalf("failed post announced %v / %d posts", r.Silent, len(p.posts))
	}
	if s.hosts["master2"].silentSince != nil {
		t.Fatal("claim not given back after a failed post")
	}
	// ...so the next tick announces it, and the next never announces it twice.
	if r = w.Tick(ctx, now); len(r.Silent) != 1 || r.Silent[0] != "master2" {
		t.Fatalf("retry announced %v", r.Silent)
	}
	if r = w.Tick(ctx, now); len(r.Silent) != 0 || len(p.posts) != 1 {
		t.Fatalf("second tick re-announced: %v, %d posts", r.Silent, len(p.posts))
	}
	// Once announced, unclaim does nothing.
	_ = s.UnclaimSilent(ctx, []string{"master2"})
	if s.hosts["master2"].silentSince == nil || s.hosts["master2"].ts == nil {
		t.Fatal("unclaim undid an announced silence")
	}
	if p.posts[0].Channel != "C1" || !strings.HasPrefix(p.posts[0].Text, "🔌 *master2 stopped reporting*") {
		t.Fatalf("post: %+v", p.posts[0])
	}
}

func TestHostWatchPanickingPosterDoesNotKillTheLoop(t *testing.T) {
	s := newStore()
	s.add("a", t0, nil)
	s.add("b", t0.Add(10*time.Minute), nil)
	p := &fakePoster{boom: 1}
	now := t0.Add(10 * time.Minute)
	w := newWatch(s, p, &now)
	w.started = t0
	w.interval = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	deadline := time.After(3 * time.Second)
	for {
		p.mu.Lock()
		n := len(p.posts)
		p.mu.Unlock()
		if n == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("loop died after the poster panicked: nothing announced")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after ctx cancel")
	}
}

func TestHostWatchStartGraceAndRecoveriesFirst(t *testing.T) {
	ctx := context.Background()
	s := newStore()
	s.add("a", t0, master())
	s.add("b", t0, master())
	p := &fakePoster{}
	now := t0
	w := newWatch(s, p, &now)
	if r := w.Tick(ctx, t0.Add(5*time.Minute+59*time.Second)); len(r.Silent) != 0 || len(p.posts) != 0 {
		t.Fatalf("silence called inside the grace: %v", r.Silent)
	}
	if r := w.Tick(ctx, t0.Add(6*time.Minute)); len(r.Silent) != 2 {
		t.Fatalf("after grace: %v", r.Silent)
	}
	// a reports again: the recovery goes into the announcement's thread, before any new silence.
	s.hosts["a"].lastSeen = t0.Add(7 * time.Minute)
	s.add("c", t0, nil)
	r := w.Tick(ctx, t0.Add(8*time.Minute))
	if len(r.Recovered) != 1 || r.Recovered[0] != "a" || len(r.Silent) != 1 || r.Silent[0] != "c" {
		t.Fatalf("tick: %+v", r)
	}
	rec := p.posts[1]
	if rec.ThreadTS != "1700.0001" || !strings.HasPrefix(rec.Text, "✅ `a` is reporting again") {
		t.Fatalf("recovery post: %+v", rec)
	}
	if !strings.HasPrefix(p.posts[2].Text, "🔌 *c stopped reporting*") {
		t.Fatalf("order: recoveries must precede silences: %+v", p.posts)
	}
}

func TestHostWatchOffConditions(t *testing.T) {
	base := Config{Enabled: true, SilentMinutes: 5, AlertChannel: "C1", HasDB: true, Tokens: 1}
	cases := map[string]func(*Config){
		"[host-watch] off (HOST_WATCH_ENABLED=false)":                     func(c *Config) { c.Enabled = false },
		"[host-watch] off — needs Postgres (set DB_HOST)":                 func(c *Config) { c.HasDB = false },
		"[host-watch] off — no VM_AGENT_TOKENS, no host reports to watch": func(c *Config) { c.Tokens = 0 },
		"[host-watch] off — no SLACK_ALERT_CHANNEL":                       func(c *Config) { c.AlertChannel = "" },
	}
	for want, mut := range cases {
		c := base
		mut(&c)
		if got := New(newStore(), &fakePoster{}, c).offReason(); got != want {
			t.Errorf("off reason %q, want %q", got, want)
		}
	}
	if got := New(newStore(), &fakePoster{}, base).offReason(); got != "" {
		t.Errorf("on config is off: %q", got)
	}
}
