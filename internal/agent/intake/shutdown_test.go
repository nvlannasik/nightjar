package intake

import (
	"context"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
)

// gatedStore holds routing inside its open-incident read until the test lets it go.
type gatedStore struct {
	*fakeStore
	in, out chan struct{}
}

func (g gatedStore) OpenForGroup(c context.Context, l map[string]string, h int) (*incidents.GroupIncident, error) {
	close(g.in)
	<-g.out
	return g.fakeStore.OpenForGroup(c, l, h)
}

func dedupKeys(w *world) []string {
	var out []string
	for _, k := range w.mr.Keys() {
		if strings.HasPrefix(k, "dedup:") {
			out = append(out, k)
		}
	}
	return out
}

// I1: routing that started before the drain and finishes after it posts nothing and releases the
// claim. The drain has passed: a run registered now would be cut at once with no notice and no resume
// job, and its claim would suppress the group for 12 h. The next Alertmanager repeat, on the next pod,
// investigates it.
func TestRoutingThatOutlivesTheDrainPostsNothingAndReleasesTheClaim(t *testing.T) {
	w := newWorld(t)
	g := newRig(w)
	work := slack.NewInFlightWork[slack.Accepted]()
	g.r.Track = WorkTracker{work}
	gate := gatedStore{fakeStore: w.store, in: make(chan struct{}), out: make(chan struct{})}
	g.r.Store = gate
	if rec := post(g.r.Handler(), "", body); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	<-gate.in // routing is under way, past the claim
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if g.r.WaitRouting(gone) {
		t.Fatal("WaitRouting reported routing done while it was still running")
	}
	if cut := work.Drain(0); len(cut) != 0 {
		t.Fatalf("nothing was tracked yet, cut = %+v", cut)
	}
	close(gate.out)
	if !g.r.WaitRouting(ctx) {
		t.Fatal("WaitRouting")
	}
	waitOrFail(t, "routing", g.r.Wait)
	if got := w.texts(); len(got) != 0 {
		t.Errorf("posts = %q: nothing may be posted after the drain", got)
	}
	if keys := dedupKeys(w); len(keys) != 0 {
		t.Errorf("the dedup claim %q is still held", keys)
	}
	if len(g.r.Unstored().Snapshot()) != 0 || len(g.r.InFlight.Remote(ctx)) != 0 {
		t.Fatal("a run was registered after the drain")
	}
}
