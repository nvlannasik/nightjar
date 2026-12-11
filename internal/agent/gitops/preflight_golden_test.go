package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

// ts_preflight_goldens.json is what the TypeScript overlay.ts, preflight.ts and registry.ts returned
// for the same inputs (a scratch tsx generator; never committed). Every section's count is pinned.
type preflightGoldens struct {
	KustomizeRef []struct {
		Name        string
		Input, Want any
	}
	FluxPath []struct {
		Name        string
		Input, Want any
	}
	Pods []struct {
		Name, Raw, Prefix string
		Want              any
	}
	Alerts []struct {
		Name, Raw, Ns, Workload string
		Want                    any
	}
	History []struct {
		Name    string
		Payload sqsgitops.Payload
		Want    map[string]any
	}
	Memory []struct {
		Name, Raw string
		To        any
		Container string
		Want      any
	}
	PeakQuery []struct{ Ns, Workload, Container, Want string }
	Image     []struct {
		Name   string
		Answer map[string]any
		Image  string
		Want   any
	}
	Flux []struct {
		Name, Raw string
		Want      any
	}
	Note []struct {
		Name   string
		Checks []sqsgitops.Check
		Want   string
	}
	ParseImage []struct {
		Image string
		Want  any
	}
	Run []struct {
		Name        string
		Workload    *Workload
		HelmRelease sqsgitops.HelmRef
		Change      *struct {
			Container string
			Changes   []sqsgitops.Change
		}
		Tools   map[string]struct{ Text, Err string }
		History *struct {
			Payload sqsgitops.Payload
			Err     string
		}
		Image *struct {
			Answer map[string]any
			Err    string
		}
		Want         any
		Asked        [][2]any
		HistorySince *string
	}
	FixedNowMs int64
}

func loadPreflightGoldens(t *testing.T) preflightGoldens {
	t.Helper()
	b, err := os.ReadFile("testdata/ts_preflight_goldens.json")
	if err != nil {
		t.Fatal(err)
	}
	var g preflightGoldens
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func count(t *testing.T, what string, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: %d golden cases, want exactly %d", what, got, want)
	}
}

// same compares through any-decoded JSON, never through a Go struct.
func same(t *testing.T, name string, got, want any) {
	t.Helper()
	b, _ := json.Marshal(got)
	var back any
	_ = json.Unmarshal(b, &back)
	if !reflect.DeepEqual(back, want) {
		t.Errorf("%s:\n got %s\nwant %v", name, b, want)
	}
}

func answerOf(m map[string]any) ImageAnswer {
	switch {
	case m["exists"] == true:
		return ImageAnswer{Verdict: ImageFound}
	case m["exists"] == false:
		return ImageAnswer{Verdict: ImageMissing}
	}
	why, _ := m["unknown"].(string)
	return ImageAnswer{Why: why}
}

func TestOverlayHelpersLikeTS(t *testing.T) {
	g := loadPreflightGoldens(t)
	count(t, "kustomizeRef", len(g.KustomizeRef), 7)
	count(t, "fluxPath", len(g.FluxPath), 13)
	for _, c := range g.KustomizeRef {
		ref, ok := KustomizeRefOf(c.Input)
		var got any
		if ok {
			got = ref
		}
		same(t, "kustomizeRef "+c.Name, got, c.Want)
	}
	for _, c := range g.FluxPath {
		p, ok := FluxPathToPrefix(c.Input)
		var got any
		if ok {
			got = p
		}
		same(t, "fluxPath "+c.Name, got, c.Want)
	}
}

func TestPureChecksLikeTS(t *testing.T) {
	g := loadPreflightGoldens(t)
	count(t, "pods", len(g.Pods), 10)
	count(t, "alerts", len(g.Alerts), 8)
	count(t, "history", len(g.History), 7)
	count(t, "memory", len(g.Memory), 11)
	count(t, "peakQuery", len(g.PeakQuery), 2)
	count(t, "image", len(g.Image), 4)
	count(t, "flux", len(g.Flux), 13)
	count(t, "note", len(g.Note), 4)
	for _, c := range g.Pods {
		same(t, "pods "+c.Name, PodsCheck(c.Raw, c.Prefix), c.Want)
	}
	for _, c := range g.Alerts {
		same(t, "alerts "+c.Name, AlertsCheck(c.Raw, c.Ns, c.Workload), c.Want)
	}
	for _, c := range g.History {
		want := any(c.Want)
		if threw, ok := c.Want["threw"]; ok { // TS throws; its caller's catch words it as "not read: …"
			want = map[string]any{"name": "Git changes (24 h)", "status": "unknown", "detail": "not read: " + threw.(string)}
		}
		same(t, "history "+c.Name, HistoryCheck(c.Payload), want)
	}
	for _, c := range g.Memory {
		same(t, "memory "+c.Name, MemoryCheck(c.Raw, sqsgitops.Change{Field: "limits.memory", From: "256Mi", To: c.To}, c.Container), c.Want)
	}
	for _, c := range g.PeakQuery {
		if got := PeakQuery(c.Ns, c.Workload, c.Container); got != c.Want {
			t.Errorf("peakQuery: %s want %s", got, c.Want)
		}
	}
	for _, c := range g.Image {
		same(t, "image "+c.Name, ImageCheck(answerOf(c.Answer), c.Image), c.Want)
	}
	for _, c := range g.Flux {
		same(t, "flux "+c.Name, FluxReleaseCheck(c.Raw, sqsgitops.HelmRef{Name: "checkout-gateway", Namespace: "flux-app"}), c.Want)
	}
	for _, c := range g.Note {
		if got := PreflightNote(c.Checks); got != c.Want {
			t.Errorf("note %s: got %q want %q", c.Name, got, c.Want)
		}
	}
}

func TestParseImageLikeTS(t *testing.T) {
	g := loadPreflightGoldens(t)
	count(t, "parseImage", len(g.ParseImage), 17)
	for _, c := range g.ParseImage {
		r, ok := ParseImage(c.Image)
		var got any
		if ok {
			got = map[string]string{"registry": r.Registry, "repository": r.Repository, "reference": r.Reference}
		}
		same(t, "parseImage "+c.Image, got, c.Want)
	}
}

// stubTools answers by tool name from a fixed table ("[]" when absent) and records every call.
type stubTools struct {
	mu      sync.Mutex
	answers map[string]struct{ Text, Err string }
	calls   [][2]any
}

func (*stubTools) Connect(context.Context) error { return nil }
func (*stubTools) Close() error                  { return nil }
func (*stubTools) Ping(context.Context) error    { return nil }
func (*stubTools) ListTools(context.Context) ([]llm.ToolDefinition, error) {
	return nil, nil
}
func (s *stubTools) CallTool(_ context.Context, name string, a map[string]any) (string, error) {
	s.mu.Lock()
	s.calls = append(s.calls, [2]any{name, a})
	s.mu.Unlock()
	ans, ok := s.answers[name]
	switch {
	case !ok:
		return "[]", nil
	case ans.Err != "":
		return "", errors.New(ans.Err)
	}
	return ans.Text, nil
}

// recClient records every GitOps request and answers history from a fixed payload.
type recClient struct {
	mu   sync.Mutex
	reqs []sqsgitops.Request
	p    sqsgitops.Payload
	err  error
}

func (c *recClient) Do(_ context.Context, r sqsgitops.Request) (sqsgitops.Payload, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reqs = append(c.reqs, r)
	return c.p, c.err
}

func TestPreflightChecksLikeTS(t *testing.T) {
	g := loadPreflightGoldens(t)
	count(t, "run", len(g.Run), 10)
	now := time.UnixMilli(g.FixedNowMs)
	for _, c := range g.Run {
		tools := &stubTools{answers: c.Tools}
		d := PreflightDeps{Tools: tools, Now: func() time.Time { return now }}
		rec := &recClient{}
		if c.History != nil {
			rec.p = c.History.Payload
			if c.History.Err != "" {
				rec.err = errors.New(c.History.Err)
			}
			d.Client = rec
		}
		var registry [][2]any
		if c.Image != nil {
			d.ImageExists = func(_ context.Context, image string) ImageAnswer {
				registry = append(registry, [2]any{"registry", image})
				if c.Image.Err != "" {
					panic(c.Image.Err) // the TS stub throws; a panic is the same unread source
				}
				return answerOf(c.Image.Answer)
			}
		}
		card := PreflightCard{Workload: c.Workload, HelmRelease: c.HelmRelease}
		if c.Change != nil {
			card.Container, card.Changes = c.Change.Container, c.Change.Changes
		}
		got := PreflightChecks(context.Background(), d, card)
		if c.Image != nil && c.Image.Err != "" {
			// safe.Call words a panic "read panicked: …"; the TS stub's Error carries just its message
			for i := range got {
				if got[i].Name == "Image exists" {
					got[i].Detail = "not read: " + c.Image.Err
				}
			}
		}
		same(t, "run "+c.Name, got, c.Want)
		asked := append(append([][2]any{}, tools.calls...), registry...)
		sort.Slice(asked, func(i, j int) bool { return asked[i][0].(string) < asked[j][0].(string) })
		same(t, "run "+c.Name+" asked", asked, anyOf(c.Asked))
		if c.HistorySince != nil {
			if len(rec.reqs) != 1 || rec.reqs[0].Since != *c.HistorySince || rec.reqs[0].Op != sqsgitops.OpHistory {
				t.Errorf("run %s: history request %+v, want since %s", c.Name, rec.reqs, *c.HistorySince)
			}
		} else if len(rec.reqs) != 0 {
			t.Errorf("run %s: unexpected history request %+v", c.Name, rec.reqs)
		}
	}
}

func anyOf(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}
