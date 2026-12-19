package intake

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
)

func TestIntakeNewRefusesMissingDeps(t *testing.T) {
	w := newWorld(t)
	full := func() Deps {
		return Deps{Poster: w.poster, Dedup: alerts.NewDedup(w.cache), InFlight: alerts.NewInFlight(w.cache), Store: w.store,
			Tools: w.tools, Shared: slack.Shared{Queue: slack.NewThreadQueue(nil)}, Investigator: &fakeInv{}}
	}
	New(full()) // the complete set builds
	cases := map[string]func(*Deps){
		"Poster": func(d *Deps) { d.Poster = nil }, "Dedup": func(d *Deps) { d.Dedup = nil },
		"InFlight": func(d *Deps) { d.InFlight = nil }, "Store": func(d *Deps) { d.Store = nil },
		"Tools": func(d *Deps) { d.Tools = nil }, "Investigator": func(d *Deps) { d.Investigator = nil },
		"Queue": func(d *Deps) { d.Shared = slack.Shared{} },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				msg, _ := recover().(string)
				if !strings.Contains(msg, name) {
					t.Fatalf("panic = %q, want it to name %s", msg, name)
				}
			}()
			d := full()
			mut(&d)
			New(d)
		})
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestLateFollowUpIsLogged(t *testing.T) {
	var buf syncBuf
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	w := newWorld(t)
	r := w.router()
	r.Followup = &fakeFollowup{}
	r.Work.Drain(0) // the drain has ended
	if !r.Draining() {
		t.Fatal("setup: not draining")
	}
	r.followUp(context.Background(), "C1", "100.1", "q?", "A")
	r.Wait()
	if err := r.postResolved(context.Background(), incidents.ResolvedThread{Channel: "C1", ThreadTs: "200.2"}, map[string]string{"alertname": "A"}, nil); err != nil {
		t.Log(err)
	}
	got := buf.String()
	for _, want := range []string{"follow-up started after the drain", "100.1", "resolved post started after the drain", "200.2"} {
		if !strings.Contains(got, want) {
			t.Errorf("log lacks %q:\n%s", want, got)
		}
	}
}
