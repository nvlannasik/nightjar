package intake

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// A panic in a turn is the thread's error line, not the pod's death (TS's try/catch did the same):
// a Go panic would kill the process, and the dead turn's 12 h dedup claim would block the re-run.
func TestAPanicInPrepareOrRenderingPostsTheErrorLineAndTheProcessSurvives(t *testing.T) {
	for name, mut := range map[string]func(*rig){
		"prepare (the change timeline read)": func(g *rig) {
			g.wk.Collect = func(context.Context, map[string]string, time.Time, []string, string) (*changes.ChangeTimeline, error) {
				panic("timeline blew up")
			}
		},
		"prepare (the recall read)": func(g *rig) {
			g.wk.Remediations = func(context.Context, map[string]string) string { panic("recall blew up") }
		},
		"rendering (the posted card)": func(g *rig) {
			g.run.answer = answerOf(t, "alert-error-rate-proposal")
			g.w.poster.FailIf = func(c slackx.Call) error {
				if c.Blocks != "" {
					panic("card blew up")
				}
				return nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(newWorld(t))
			mut(g)
			g.start(plainJob())
			posts := g.w.texts()
			last := posts[len(posts)-1]
			if !strings.Contains(last, "I could not investigate this alert") || !strings.Contains(last, "panicked") {
				t.Fatalf("the last post is %q: want the error line", last)
			}
			if len(g.w.open()) != 0 {
				t.Error("the turn was not finished")
			}
			if len(g.r.Unstored().Snapshot()) != 0 {
				t.Error("Finish did not run: the run is still registered")
			}
		})
	}
}

// Two follow-ups on one thread run in the order they were asked: Go links the turn into the chain
// before it returns, where a goroutine calling Run races for its place (TS alerts.ts:167).
func TestTwoFollowUpsOnOneThreadRunInCallOrder(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	for i := range 200 {
		th := "T" + strconv.Itoa(i)
		r.followUp(ctx, "C1", th, "first", "A")
		r.followUp(ctx, "C1", th, "second", "A")
	}
	r.Wait()
	w.fu.mu.Lock()
	defer w.fu.mu.Unlock()
	seen := map[string][]string{}
	for i, th := range w.fu.threads {
		seen[th] = append(seen[th], w.fu.questions[i])
	}
	if len(seen) != 200 {
		t.Fatalf("threads answered: %d", len(seen))
	}
	for th, qs := range seen {
		if len(qs) != 2 || qs[0] != "first" || qs[1] != "second" {
			t.Fatalf("thread %s answered %v: want first, second", th, qs)
		}
	}
}

type panicStore struct{ *fakeStore }

func (panicStore) OpenForGroup(context.Context, map[string]string, int) (*incidents.GroupIncident, error) {
	panic("store blew up")
}

// I4: a panic in routing, past the claim, is not the pod's death (the routing goroutine is guarded) and
// releases the claim, so the next Alertmanager repeat routes the group again.
func TestAPanicInRoutingReleasesTheClaimAndThePodSurvives(t *testing.T) {
	w := newWorld(t)
	r := w.router()
	r.Store = panicStore{w.store}
	if rec := post(r.Handler(), "", body); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	r.Wait()
	if keys := dedupKeys(w); len(keys) != 0 {
		t.Fatalf("the claim %q is still held", keys)
	}
	if got := w.texts(); len(got) != 0 {
		t.Fatalf("posts %q", got)
	}
}
