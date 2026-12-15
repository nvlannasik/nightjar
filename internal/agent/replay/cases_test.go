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

// golden is the TS replay (devops-ai-agent src/replay, cb8ec30) of each case: the answer's sha256, the
// exact ordered gate list (the proposal phase's included) and the sha256 of the proposal's refusal
// reason, "" for none. Expect is a subset check with an empty answer.must in most cases, so it alone
// cannot see a changed answer, an extra gate or a reworded refusal; these can. Regenerate from the TS
// replay, never from the Go one.
var golden = map[string]struct {
	answer  string
	gates   []string
	refused string
	// calls is the proposal phase's ordered tool calls, `name {args sorted}`, from the TS replay.
	calls []string
}{
	"alert-cert-healthy-not-renewed": {"b8100a03857407350090dd1cc967b94a9af4390f78911fe22980eab7df65b507",
		[]string{"log-gap:nudge", "runbook:dropped", "log-gap:accepted", "remediation-replacement:refused"}, "", []string{"k8s_list_deployments {\"namespace\":\"devops-tools\"}", "k8s_list_pods {\"namespace\":\"devops-tools\"}"}},
	"alert-crashloop-resize-unrelated-oom": {"daaa2483401eba77fcea85f6d5c4eb9ee97b5e8a22a7b0d2eb6aa1b23a53602a",
		[]string{"iteration-ceiling:forced", "unsafe-advice:footer", "remediation-replacement:refused", "remediation-resource-fault:refused"},
		"f6083d90022ee37be97c4beebaaf6fa93e8f88e6ba5ba08ca3b228a7ca12f3d1", []string{"k8s_list_deployments {\"namespace\":\"default\"}", "k8s_list_pods {\"namespace\":\"default\"}", "k8s_list_deployments {\"namespace\":\"default\"}", "k8s_recommend_resources {\"namespace\":\"default\",\"workload\":\"cloudflared-deployment\"}"}},
	"alert-error-rate-proposal": {"2a964daf811bdba4b380dd4d59d9453d8975c11ad3dc34bc41a77520fb384dfa",
		[]string{"rca-completeness:nudge", "confidence-cap:kept-high", "offer:stripped", "rca-completeness:accepted", "remediation-replacement:refused", "remediation-image:refused"},
		"0296b90aac20329293ad16ad723b1fd2e1277a49f23e8715fe2ad82d7bd057a1", []string{"k8s_list_deployments {\"namespace\":\"sample-apps\"}", "k8s_list_pods {\"namespace\":\"sample-apps\"}", "k8s_list_deployments {\"namespace\":\"sample-apps\"}", "k8s_list_deployments {\"namespace\":\"sample-apps\"}"}},
	"alert-latency-proposal": {"07b51bd1c7ba51ccb9fc7a32daf82b521b25639a2c901a701cb56ca7f9531f1a",
		[]string{"log-gap:nudge", "offer:stripped", "log-gap:accepted", "remediation-replacement:refused", "remediation-image:refused"},
		"5085f2c0b68df0ed7cb01e353e6673d43146bc85659361b990bbf9b9580c5e87", []string{"k8s_list_deployments {\"namespace\":\"sample-apps\"}", "k8s_list_pods {\"namespace\":\"sample-apps\"}", "k8s_list_deployments {\"namespace\":\"sample-apps\"}", "k8s_list_deployments {\"namespace\":\"sample-apps\"}"}},
	"alert-log-spike-proposal": {"393078fbebb03109b4846ee0b9f1d39c2fd6ee9217190fc46e5467203388f117",
		[]string{"offer:stripped", "remediation-scale:refused", "remediation-replacement:refused"},
		"8aa22bccaf37d38a82e6aebad712c07354e67812884d56e75e09e2ee68bec94d", []string{"k8s_list_deployments {\"namespace\":\"sample-apps\"}", "k8s_list_deployments {\"namespace\":\"sample-apps\"}", "k8s_list_deployments {\"namespace\":\"sample-apps\"}"}},
	"mention-cluster-status-healthy": {"d8e5957c8fe6ace2baf6ebfad843472e8f2492d1375246f4b3ec5a226f4ddaf2", nil, "", []string{}},
}

// tsDiverged is where the TS replay reports a divergence, per case; no entry = TS completes. Go must agree
// both ways: it is compared whenever Go diverged OR the case has an entry. The cert case diverges in the
// proposal phase at the refusal's re-ask of the model; its kind gate's unrecorded k8s_list_deployments read
// (in its golden calls) comes first, but both replays report the LLM's divergence before the MCP's.
var tsDiverged = map[string]string{
	"alert-cert-healthy-not-renewed": "LLM #2 on 1790962747.342369 (proposal) — the trace has 1",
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

// caseProblems is the phase gate for one replayed case; empty = it passes. The investigation must
// finish and consume its whole recording. The proposal phase may fall short of its recording in two
// ways, because the recorded proposals predate the refusal gates (a recorded card is now refused): a
// refusal may leave a recorded dry-run (dry_run: true) unserved, never a read or a model turn; and, for a
// case that allows it (score.ts: allowDiverge), a refusal's re-ask of the model the recording has no
// turn for diverges. Score, the answer hash, the exact gate list, the proposal-phase calls, the
// divergence point and the refusal hash still apply in both.
func caseProblems(c Case, r Result) []string {
	var p []string
	scored := r
	switch {
	case r.Outcome == OutcomeDiverged && r.InProposal && c.Expect.AllowDiverge:
		scored.Outcome = OutcomeCompleted
	case r.Outcome != OutcomeCompleted:
		p = append(p, "replay "+r.Outcome+": "+r.Where)
	case r.Proposal != nil && r.Proposal.Refused != "" && r.ProposalUnservedReads != "":
		p = append(p, "proposal phase: "+r.ProposalUnservedReads) // a refusal may skip only a recorded dry-run
	case (r.Proposal == nil || r.Proposal.Refused == "") && r.ProposalUnserved != "":
		p = append(p, "proposal phase: "+r.ProposalUnserved)
	}
	if v := Score(scored, c.Expect); v.Outcome != OutcomePassed {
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
	var refused string
	if r.Proposal != nil && r.Proposal.Refused != "" {
		sum := sha256.Sum256([]byte(r.Proposal.Refused))
		refused = hex.EncodeToString(sum[:])
	}
	if !slices.Equal(r.ProposalCalls, g.calls) {
		p = append(p, fmt.Sprintf("proposal-phase calls %q, TS %q", r.ProposalCalls, g.calls))
	}
	if want, ts := tsDiverged[c.Name]; (r.Outcome == OutcomeDiverged || ts) && (r.Outcome != OutcomeDiverged || r.Where != want) {
		p = append(p, fmt.Sprintf("divergence %q (%s), TS %q", r.Where, r.Outcome, want))
	}
	if refused != g.refused {
		p = append(p, fmt.Sprintf("refusal differs from TS: %+v", r.Proposal))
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
			r := Replay(context.Background(), c, cfg)
			t.Logf("%s proposal=%+v gates=%v", r.Outcome, r.Proposal, r.Gates)
			for _, p := range caseProblems(c, r) {
				t.Error(p)
			}
		})
	}
}

// M17: the divergence is compared both ways: a case TS reports diverged fails when Go completes it.
func TestDivergenceIsComparedBothWays(t *testing.T) {
	cfg := hermeticConfig(t)
	checked := 0
	for _, c := range readCases(t) {
		if _, ts := tsDiverged[c.Name]; !ts {
			continue
		}
		checked++
		r := Replay(context.Background(), c, cfg)
		r.Outcome, r.Where = OutcomeCompleted, ""
		if !slices.ContainsFunc(caseProblems(c, r), func(p string) bool { return strings.HasPrefix(p, "divergence ") }) {
			t.Errorf("%s: TS diverges, a Go run that completes passed", c.Name)
		}
	}
	if checked == 0 {
		t.Fatal("no case TS reports diverged: this test proves nothing")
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

// The proposal phase is really scored: a case that expects a card, or a refusal where the recording
// holds none, fails (in memory; the cases on disk are untouched).
func TestProposalPhaseIsScored(t *testing.T) {
	cfg := hermeticConfig(t)
	flip := "k8s_rollout_restart"
	for _, c := range readCases(t) {
		if c.Expect.Proposal == nil {
			continue
		}
		c.Expect.Proposal = &ProposalExpect{Action: &flip}
		if len(caseProblems(c, Replay(context.Background(), c, cfg))) == 0 {
			t.Errorf("%s: a wrong expected proposal passed", c.Name)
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
