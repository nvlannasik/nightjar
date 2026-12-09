package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// call is one recorder call in the golden's shape: ["gate", name, outcome, detail] | ["resolve", r].
type call []any

type fakeRec struct{ calls []call }

func (f *fakeRec) Gate(_ context.Context, _, name, outcome, detail string, extra map[string]any) {
	c := call{"gate", name, outcome, detail}
	if extra != nil {
		c = append(c, extra)
	}
	f.calls = append(f.calls, c)
}
func (f *fakeRec) ResolveNudge(_ string, r trace.NudgeResolution) {
	f.calls = append(f.calls, call{"resolve", string(r)})
}
func (f *fakeRec) End(_ string, p map[string]any) {
	f.calls = append(f.calls, call{"end", p["answer"], p["llmCalls"], p["toolCalls"]})
}

type fakeHost struct {
	hist     []wire.Message
	names    []string
	appended []wire.Message
	rec      *fakeRec
}

func (h *fakeHost) History(context.Context, string) ([]wire.Message, error) { return h.hist, nil }
func (h *fakeHost) Append(_ context.Context, _ string, m wire.Message) error {
	h.appended = append(h.appended, m)
	return nil
}
func (h *fakeHost) SkillNames() []string { return h.names }
func (h *fakeHost) Trace() GateRecorder  { return h.rec }

type gateStep struct {
	Set      map[string]any
	Reply    string
	Stop     string
	Out      *string
	Appended []wire.Message
	Calls    [][]any
	State    map[string]any
}

type gateScenario struct {
	Name      string
	Mode      string
	Grounding *string
	MaxIter   *int `json:"maxIterations"`
	History   []wire.Message
	Skills    []struct {
		Name, Body string
		Shape      bool
	}
	SkillNames []string
	Init       map[string]any
	Steps      []gateStep
}

type gatesGolden struct {
	Scenarios []gateScenario
	Finalize  []struct {
		Name    string
		Mode    string
		Depth   int
		Unbound bool
		Saw     bool
		Text    string
		Out     string
		Calls   [][]any
	}
	Image []struct {
		Answer, Observed string
		Repo             *string
	}
	Offers  []struct{ In, Out string }
	Notices map[string]string
}

func loadGates(t *testing.T) gatesGolden {
	t.Helper()
	b, err := os.ReadFile("testdata/gates_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g gatesGolden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func patch(s *RunState, p map[string]any) {
	for k, v := range p {
		n, _ := v.(float64)
		b, _ := v.(bool)
		switch k {
		case "iterations":
			s.Iterations = int(n)
		case "toolRounds":
			s.ToolRounds = int(n)
		case "sawLogLines":
			s.SawLogLines = b
		case "toolsDisabled":
			s.ToolsDisabled = b
		case "rcaGapNudged":
			s.RcaGapNudged = b
		default:
			panic("unknown state key " + k)
		}
	}
}

func strp(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func stateOf(s *RunState) map[string]any {
	return map[string]any{
		"noEvidenceNudged": s.NoEvidenceNudged, "logGapNudged": s.LogGapNudged, "imageGapNudged": s.ImageGapNudged,
		"rcaGapNudged": s.RcaGapNudged, "scopeDeclineNudged": s.ScopeDeclineNudged, "groundingNudged": s.GroundingNudged,
		"adviceNudged": s.AdviceNudged, "heldBy": nilIfEmpty(string(s.HeldBy)), "groundingHeld": strp(s.GroundingHeld),
		"adviceHeld": strp(s.AdviceHeld), "adviceFallback": strp(s.AdviceFallback),
		"preNudgeSummary": s.PreNudgeSummary, "toolRoundsAtNudge": float64(s.ToolRoundsAtNudge),
	}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil // TS: heldBy is null when no gate holds an answer
	}
	return s
}

func normCalls(cs []call) [][]any {
	out := [][]any{}
	for _, c := range cs {
		// the golden's gate rows are 4 long: extra payloads are finalize's alone
		out = append(out, []any(c))
	}
	return out
}

func asJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

// TestSettleAnswerMatchesTS replays every scenario of the TS gate chain (scratch generator over
// agent/loop/answer-gates.ts) and compares each step's returned answer, appended notice, recorded
// gate calls and every flag the gates own.
func TestSettleAnswerMatchesTS(t *testing.T) {
	for _, sc := range loadGates(t).Scenarios {
		t.Run(sc.Name, func(t *testing.T) {
			var loaded []*skills.Skill
			for _, k := range sc.Skills {
				s := &skills.Skill{Name: k.Name, Body: k.Body}
				if k.Shape {
					s.WhenSource = "mode:alert"
					s.When = regexp.MustCompile("x")
				}
				loaded = append(loaded, s)
			}
			s := NewRunState(loaded)
			patch(s, sc.Init)
			mode := ModeAlert
			if sc.Mode != "" {
				mode = RunMode(sc.Mode)
			}
			rc := &RunCtx{ThreadID: "t1", Mode: mode, MaxIterations: 10, Deadline: time.Now().Add(10 * time.Minute), StartedAt: time.Now()}
			if sc.MaxIter != nil {
				rc.MaxIterations = *sc.MaxIter
			}
			if sc.Grounding != nil {
				rc.Opts.Grounding = *sc.Grounding
			}
			h := &fakeHost{hist: sc.History, names: sc.SkillNames, rec: &fakeRec{}}
			for i, st := range sc.Steps {
				patch(s, st.Set)
				h.appended, h.rec.calls = nil, nil
				stop := st.Stop
				if stop == "" {
					stop = "end_turn"
				}
				resp := llm.Response{Response: wire.Response{StopReason: stop, Content: []wire.ContentBlock{{Type: "text", Text: st.Reply}}}}
				out, done, err := SettleAnswer(context.Background(), h, rc, s, resp)
				if err != nil {
					t.Fatal(err)
				}
				if done != (st.Out != nil) || (done && out != *st.Out) {
					t.Fatalf("step %d: out %q done=%v, TS %v", i, out, done, strp(st.Out))
				}
				if !reflect.DeepEqual(append([]wire.Message{}, h.appended...), append([]wire.Message{}, st.Appended...)) {
					t.Errorf("step %d appended %s, TS %s", i, asJSON(h.appended), asJSON(st.Appended))
				}
				if asJSON(normCalls(h.rec.calls)) != asJSON(st.Calls) {
					t.Errorf("step %d calls %s, TS %s", i, asJSON(h.rec.calls), asJSON(st.Calls))
				}
				if asJSON(stateOf(s)) != asJSON(st.State) {
					t.Errorf("step %d state %s, TS %s", i, asJSON(stateOf(s)), asJSON(st.State))
				}
			}
		})
	}
}

func TestFinalizeMatchesTS(t *testing.T) {
	for _, c := range loadGates(t).Finalize {
		t.Run(c.Name, func(t *testing.T) {
			s := NewRunState(nil)
			s.Iterations, s.TotalToolCalls, s.SawLogLines = 3, 7, c.Saw
			mode := ModeAlert
			if c.Mode != "" {
				mode = RunMode(c.Mode)
			}
			rc := &RunCtx{ThreadID: "t1", Mode: mode, Depth: c.Depth, StartedAt: time.Now().Add(-5 * time.Millisecond)}
			ctx := context.Background()
			if c.Unbound {
				ctx = cluster.WithCluster(ctx, nil)
			}
			rec := &fakeRec{}
			out := FinalizeAnswer(ctx, rc, s, rec, c.Text)
			if out != c.Out {
				t.Errorf("out %q, TS %q", out, c.Out)
			}
			got := normCalls(rec.calls)
			for i, c := range got {
				if len(c) == 4 && c[0] == "gate" { // the finalize golden writes an absent payload as null
					got[i] = append(c, nil)
				}
			}
			if asJSON(got) != asJSON(c.Calls) {
				t.Errorf("calls %s, TS %s", asJSON(got), asJSON(c.Calls))
			}
		})
	}
}

// done() read the loop's counters when it was CALLED: the footer must not be one round short.
func TestFinalizeReportsStateAtCallTime(t *testing.T) {
	var meta RunMeta
	rc := &RunCtx{ThreadID: "t1", Mode: ModeAlert, StartedAt: time.Now(), Opts: InvestigateOptions{OnComplete: func(m RunMeta) { meta = m }}}
	s := NewRunState(nil)
	s.Iterations, s.TotalToolCalls = 3, 7
	s.LastResponse = &llm.Response{Backend: "b", Model: "m", Route: "heavy", Descended: "why"}
	FinalizeAnswer(context.Background(), rc, s, &fakeRec{}, "plain")
	if meta.Rounds != 3 || meta.ToolCalls != 7 || meta.Backend != "b" || meta.Model != "m" || meta.Route != "heavy" || meta.Descended != "why" {
		t.Errorf("%+v", meta)
	}
}

func TestImageGapRepoMatchesTS(t *testing.T) {
	for _, c := range loadGates(t).Image {
		got := ImageGapRepo(c.Answer, c.Observed)
		if (got == "") != (c.Repo == nil) || (c.Repo != nil && got != *c.Repo) {
			t.Errorf("%q: %q, TS %v", c.Answer, got, strp(c.Repo))
		}
	}
}

func TestStripOfferMatchesTS(t *testing.T) {
	for _, c := range loadGates(t).Offers {
		if got := StripOffer(c.In); got != c.Out {
			t.Errorf("%q: %q, TS %q", c.In, got, c.Out)
		}
	}
}

func TestGateNoticesAreTheTSOnes(t *testing.T) {
	g := loadGates(t).Notices
	if UngroundedNotice([]string{"a-b", "c-d"}) != g["ungrounded"] || UngroundedNotice([]string{"pod-lister"}) != g["ungrounded1"] {
		t.Error("UNGROUNDED_NOTICE differs from TS")
	}
	if ImageGapNotice != g["imageGap"] {
		t.Error("IMAGE_GAP_NOTICE differs from TS")
	}
}

// Every gate SettleAnswer or FinalizeAnswer can record is in the closed list the dashboard reads.
func TestRecordedGatesAreInTheClosedList(t *testing.T) {
	g := loadGates(t)
	seen := map[string]bool{}
	for _, sc := range g.Scenarios {
		for _, st := range sc.Steps {
			for _, c := range st.Calls {
				if c[0] == "gate" {
					seen[fmt.Sprint(c[1])] = true
				}
			}
		}
	}
	for _, f := range g.Finalize {
		for _, c := range f.Calls {
			if c[0] == "gate" {
				seen[fmt.Sprint(c[1])] = true
			}
		}
	}
	for n := range seen {
		if !trace.IsGate(n) {
			t.Errorf("%q is not a gate name", n)
		}
	}
	if !strings.Contains(strings.Join(trace.GateNames, ","), "unsafe-advice") {
		t.Fatal("closed list lost unsafe-advice")
	}
}
