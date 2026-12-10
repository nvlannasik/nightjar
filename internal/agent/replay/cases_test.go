package replay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/replay/cases"
)

// golden is the TS replay (devops-ai-agent src/replay, cb8ec30) of each case's investigation alone,
// its proposal run removed: the answer's sha256 and the exact ordered gate list. Expect is a subset
// check with an empty answer.must in most cases, so it alone cannot see a changed answer or an extra
// gate; these can. Regenerate from the TS replay, never from the Go one.
var golden = map[string]struct {
	answer string
	gates  []string
}{
	"alert-cert-healthy-not-renewed": {"b8100a03857407350090dd1cc967b94a9af4390f78911fe22980eab7df65b507",
		[]string{"log-gap:nudge", "runbook:dropped", "log-gap:accepted"}},
	"alert-crashloop-resize-unrelated-oom": {"daaa2483401eba77fcea85f6d5c4eb9ee97b5e8a22a7b0d2eb6aa1b23a53602a",
		[]string{"iteration-ceiling:forced", "unsafe-advice:footer"}},
	"alert-error-rate-proposal": {"2a964daf811bdba4b380dd4d59d9453d8975c11ad3dc34bc41a77520fb384dfa",
		[]string{"rca-completeness:nudge", "confidence-cap:kept-high", "offer:stripped", "rca-completeness:accepted"}},
	"alert-latency-proposal": {"07b51bd1c7ba51ccb9fc7a32daf82b521b25639a2c901a701cb56ca7f9531f1a",
		[]string{"log-gap:nudge", "offer:stripped", "log-gap:accepted"}},
	"alert-log-spike-proposal": {"393078fbebb03109b4846ee0b9f1d39c2fd6ee9217190fc46e5467203388f117",
		[]string{"offer:stripped"}},
	"mention-cluster-status-healthy": {"d8e5957c8fe6ace2baf6ebfad843472e8f2492d1375246f4b3ec5a226f4ddaf2", nil},
}

// hermeticConfig is the agent's config from its defaults alone: every variable but the OS and Go
// toolchain ones is cleared for the test, so a developer's shell cannot change a replay.
func hermeticConfig(t *testing.T) config.Config {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "" || k == "PATH" || k == "HOME" || k == "TMPDIR" || strings.HasPrefix(k, "GO") {
			continue
		}
		t.Setenv(k, "") // restores the value after the test
		_ = os.Unsetenv(k)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func readCases(t *testing.T) []Case {
	t.Helper()
	dirs, err := fs.ReadDir(cases.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	var out []Case
	for _, d := range dirs {
		if d.IsDir() {
			c, err := ReadCase(cases.FS, d.Name())
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		t.Fatal("no cases embedded")
	}
	return out
}

// caseProblems is the phase gate for one replayed case; empty = it passes.
func caseProblems(c Case, r Result) []string {
	var p []string
	// 3c runs no proposal phase, so every divergence is the investigation's. allowDiverge, which TS
	// earned on a proposal-phase divergence, cannot excuse it.
	if r.Outcome != OutcomeCompleted {
		p = append(p, "investigation "+r.Outcome+": "+r.Where)
	}
	if v := Score(r, c.Expect); v.Outcome != OutcomePassed {
		p = append(p, "score "+v.Outcome+": "+strings.Join(v.Why, "; "))
	}
	g, ok := golden[c.Name]
	if !ok {
		return append(p, "no TS golden for this case")
	}
	if sum := sha256.Sum256([]byte(r.Answer)); hex.EncodeToString(sum[:]) != g.answer {
		p = append(p, fmt.Sprintf("answer differs from TS: %.300q", r.Answer))
	}
	if !slices.Equal(r.Gates, g.gates) {
		p = append(p, fmt.Sprintf("gates %v, TS %v", r.Gates, g.gates))
	}
	return p
}

// TestEveryReplayCasePasses replays every recorded production case offline against the code under
// test (spec §8.3): the phase gate. A failure is a loop, gate or guard change that would have decided
// a real incident differently; fix it there, never here.
func TestEveryReplayCasePasses(t *testing.T) {
	cfg := hermeticConfig(t)
	all := readCases(t)
	if len(all) != len(golden) {
		t.Errorf("%d cases, %d goldens", len(all), len(golden))
	}
	for _, c := range all {
		t.Run(c.Name, func(t *testing.T) {
			if c.Expect.AllowDiverge {
				t.Log("allowDiverge (a proposal-phase divergence) — pending 3e")
			}
			for _, p := range Score(Result{}, c.Expect).Pending {
				t.Log(p)
			}
			for _, p := range caseProblems(c, Replay(context.Background(), c, cfg)) {
				t.Error(p)
			}
		})
	}
}

// The developer's shell must not reach a replay: under an env that changes every alert case when read
// (a cluster binding caps confidence, a router with no backends fails), the hermetic config still
// replays every case exactly as TS did.
func TestReplayIgnoresTheDevelopersEnv(t *testing.T) {
	cfg := hermeticConfig(t)
	for k, v := range map[string]string{"MCP_LOCAL_CLUSTER": "dev", "SUBAGENT_ENABLED": "true", "SUBAGENT_TOOL_ROUNDS": "1",
		"LLM_PROVIDER": "router", "MAX_TOKENS": "100000"} {
		t.Setenv(k, v)
	}
	all := readCases(t)
	if loaded, err := config.Load(); err == nil {
		if len(caseProblems(all[0], Replay(context.Background(), all[0], loaded))) == 0 {
			t.Fatal("the hostile env changes nothing when read: this test proves nothing")
		}
	}
	for _, c := range all {
		if p := caseProblems(c, Replay(context.Background(), c, cfg)); len(p) > 0 {
			t.Errorf("%s: %v", c.Name, p)
		}
	}
}

func investigatePhase(tr Trace, kind string) []int {
	of := phases(tr)
	var at []int
	for i, e := range tr.Events {
		if e.Kind == kind && phaseOf(of[e.str("run")]) == PhaseInvestigate {
			at = append(at, i)
		}
	}
	return at
}

// withMaxIterations rewrites the recorded start's opts.maxIterations.
func withMaxIterations(c Case, n int) Case {
	i := slices.IndexFunc(c.Trace.Events, func(e Event) bool { return e.Kind == "start" && e.str("phase") == PhaseInvestigate })
	e := c.Trace.Events[i]
	var o map[string]any
	_ = json.Unmarshal(e.Payload["opts"], &o)
	o["maxIterations"] = n
	e.Payload = maps.Clone(e.Payload)
	e.Payload["opts"], _ = json.Marshal(o)
	c.Trace.Events[i] = e
	return c
}

// caseMutations are the review's probes: each is a run the gate must refuse. ok=false = not applicable.
var caseMutations = []struct {
	name  string
	apply func(c Case) (Case, bool)
}{
	{"P1 last investigate turn missing", func(c Case) (Case, bool) {
		at := investigatePhase(c.Trace, "llm")
		c.Trace.Events = slices.Delete(c.Trace.Events, at[len(at)-1], at[len(at)-1]+1)
		return c, true
	}},
	{"P2 first investigate tool result missing", func(c Case) (Case, bool) {
		at := investigatePhase(c.Trace, "tool")
		c.Trace.Events = slices.Delete(c.Trace.Events, at[0], at[0]+1)
		return c, true
	}},
	{"P3 a recorded turn the run never asks for", func(c Case) (Case, bool) {
		at := investigatePhase(c.Trace, "llm")
		c.Trace.Events = slices.Insert(c.Trace.Events, at[len(at)-1]+1, c.Trace.Events[at[len(at)-1]])
		return c, true
	}},
	{"P5 only the first investigate turn kept", func(c Case) (Case, bool) {
		at := investigatePhase(c.Trace, "llm")
		for i := len(at) - 1; i > 0; i-- {
			c.Trace.Events = slices.Delete(c.Trace.Events, at[i], at[i]+1)
		}
		return c, true
	}},
	{"P7 iteration ceiling one call early", func(c Case) (Case, bool) {
		return withMaxIterations(c, loop.MaxIterations-1), slices.Contains(golden[c.Name].gates, "iteration-ceiling:forced")
	}},
}

func TestCaseGateRefusesMutatedRuns(t *testing.T) {
	cfg := hermeticConfig(t)
	for _, c := range readCases(t) {
		for _, m := range caseMutations {
			mc := c
			mc.Trace.Events = slices.Clone(c.Trace.Events)
			mc, ok := m.apply(mc)
			if !ok {
				continue
			}
			t.Run(m.name+"/"+c.Name, func(t *testing.T) {
				if len(caseProblems(mc, Replay(context.Background(), mc, cfg))) == 0 {
					t.Error("a mutated run passed the gate")
				}
			})
		}
		// P4: what the scorer alone cannot see — a different answer, gate outcome or extra gate.
		r := Replay(context.Background(), c, cfg)
		for name, bad := range map[string]Result{
			"answer":     {Outcome: r.Outcome, Answer: r.Answer + " ", Gates: r.Gates},
			"extra gate": {Outcome: r.Outcome, Answer: r.Answer, Gates: append(slices.Clone(r.Gates), "no-evidence:nudge")},
		} {
			if len(caseProblems(c, bad)) == 0 {
				t.Errorf("P4 %s/%s: a changed result passed the gate", name, c.Name)
			}
		}
	}
}
