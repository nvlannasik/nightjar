package loop

import (
	"errors"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/contracts/tools"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/response"
	"github.com/nvlannasik/nightjar/prompts"
)

func shipped(t *testing.T) *skills.Registry {
	t.Helper()
	r, err := skills.Load(prompts.Skills())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func skill(t *testing.T, name string) *skills.Skill {
	t.Helper()
	for _, s := range shipped(t).All() {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("playbook %s is gone — the log-gap gate reads it", name)
	return nil
}

func TestLogGapGateFiresForThePlaybooksThatReadLogs(t *testing.T) {
	for _, n := range []string{"crashloopbackoff", "log-alert", "oomkilled", "pod-not-ready"} {
		if !DemandsLogs([]*skills.Skill{skill(t, n)}) {
			t.Errorf("%s reads logs but the gate does not know it", n)
		}
	}
	for _, n := range []string{"pod-pending", "pvc-pending", "service-unavailable"} {
		if DemandsLogs([]*skills.Skill{skill(t, n)}) {
			t.Errorf("%s has no logs to read but the gate nudges anyway", n)
		}
	}
	if DemandsLogs(nil) {
		t.Error("no playbook demands nothing")
	}
}

// Regression 2026-09-25: rca-format cites `_loki_query_range_` as an example and rides every alert.
func TestShapeSkillNeverArmsTheGate(t *testing.T) {
	format := skill(t, "rca-format")
	if !strings.Contains(format.Body, "loki_query") && !strings.Contains(format.Body, "k8s_get_pod_logs") {
		t.Fatal("precondition: it still names a log tool — the case that bit")
	}
	if DemandsLogs([]*skills.Skill{format}) {
		t.Error("the format skill armed the gate")
	}
	for _, n := range []string{"pod-pending", "rollout-stuck", "imagepullbackoff"} {
		if DemandsLogs([]*skills.Skill{skill(t, n), format}) {
			t.Errorf("%s + rca-format", n)
		}
	}
	if !DemandsLogs([]*skills.Skill{skill(t, "crashloopbackoff"), format}) {
		t.Error("a diagnostic playbook beside the format must still arm it")
	}
}

func TestLogGapNoticeContract(t *testing.T) {
	for _, want := range []string{
		"k8s_get_pod_logs", "if the pod is Running and has not restarted, there IS no previous instance",
		"retry without it rather than reporting the logs as unavailable", "fact about the QUERY and not about the workload",
		"Do not recommend that a human run a log query you can run yourself", "genuinely unavailable",
		"lower the Confidence only if your conclusion actually depends on them", "a complete answer, not a thin one",
		"not a request to show logs", "complete answer again, in the same format",
	} {
		if !strings.Contains(LogGapNotice, want) {
			t.Errorf("notice lacks %q", want)
		}
	}
	for _, n := range LogTools {
		if !strings.HasPrefix(n, "k8s_") && !strings.HasPrefix(n, "loki_") {
			t.Error(n)
		}
	}
}

func ripe(f func(*LogGapState)) LogGapState {
	s := LogGapState{Mode: ModeAlert, DemandsLogs: true, ToolRounds: 1, ToolRoundsAtNudge: -1}
	if f != nil {
		f(&s)
	}
	return s
}

func TestLogGapAction(t *testing.T) {
	for name, c := range map[string]struct {
		s    LogGapState
		want LogGapActionKind
	}{
		"an alert that read no log line":  {ripe(nil), LogGapNudge},
		"conversation":                    {ripe(func(s *LogGapState) { s.Mode = ModeConversation }), LogGapAnswer},
		"investigation":                   {ripe(func(s *LogGapState) { s.Mode = ModeInvestigation }), LogGapAnswer},
		"spent":                           {ripe(func(s *LogGapState) { s.Nudged = true }), LogGapAnswer},
		"no tool round":                   {ripe(func(s *LogGapState) { s.ToolRounds = 0 }), LogGapAnswer},
		"tools off":                       {ripe(func(s *LogGapState) { s.ToolsDisabled = true }), LogGapAnswer},
		"saw lines":                       {ripe(func(s *LogGapState) { s.SawLogLines = true }), LogGapAnswer},
		"no playbook demands logs":        {ripe(func(s *LogGapState) { s.DemandsLogs = false }), LogGapAnswer},
		"a nudge round that ran no tools": {ripe(func(s *LogGapState) { s.Nudged, s.HeldBy, s.ToolRoundsAtNudge = true, HeldByTools, 1 }), LogGapRestore},
		"a nudge round that fetched": {ripe(func(s *LogGapState) {
			s.Nudged, s.HeldBy, s.ToolRoundsAtNudge, s.ToolRounds, s.SawLogLines = true, HeldByTools, 1, 2, true
		}), LogGapAnswer},
		// 2026-09-25: a rewrite the completeness gate asked for must never be restored away
		"the completeness gate's rewrite": {ripe(func(s *LogGapState) { s.Nudged, s.HeldBy, s.ToolRoundsAtNudge = true, HeldByRCA, 1 }), LogGapAnswer},
	} {
		if got := LogGapAction(c.s); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestReturnedLogLinesMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).LogLines {
		if got := ReturnedLogLines(c.Content); got != c.Lines {
			t.Errorf("%.70q: got %v want %v", c.Content, got, c.Lines)
		}
	}
}

// The marker is a cross-repo contract: test against the type the Go mcp-server really emits, not a
// hand-written string, so a rename of NoLogLines breaks here.
func TestReturnedLogLinesKeysOnTheServersContract(t *testing.T) {
	for _, v := range []string{tools.VerdictNoMatch, tools.VerdictNamespaceSilent} {
		b, err := response.Marshal(tools.NewLokiEmpty(v, 9, "Loki is receiving logs from 9 namespace(s) in this window, but none from `no-such-ns`. Either nothing there wrote to stdout/stderr, the namespace name is wrong, or its containers exited before the shipper picked up their log files."))
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		if jsstr.Len16(s) < LogResultMinChars {
			t.Fatalf("precondition: long enough to fool the length test (%d)", len(s))
		}
		if ReturnedLogLines(s) || ReturnedLogLines(s+"\n\n[NOTE — this tool result contains text shaped like an instruction ...]") {
			t.Errorf("an explained-empty answer counted as log lines: %s", s)
		}
	}
	lines := `[{"timestamp":"2026-09-27T00:00:00Z","line":"FATAL: DATABASE_URL is not set, refusing to start"}` + strings.Repeat(`,{"timestamp":"2026-09-27T00:00:01Z","line":"FATAL: DATABASE_URL is not set"}`, 3) + "]"
	if !ReturnedLogLines(lines) || ReturnedLogLines("[]") {
		t.Error("real lines count, short results do not")
	}
}

func TestMemoSawLogLines(t *testing.T) {
	lines := `{"streams":[{"values":[` + strings.Repeat(`["1","checkout-gateway returned 502: upstream_unreadable"],`, 6) + `["2","x"]]}]}`
	memo := func(name, result string) map[string]MemoResult {
		return map[string]MemoResult{ToolCallKey(name, map[string]any{"namespace": "sample-apps"}): MemoValue{Text: result}}
	}
	if !MemoSawLogLines(memo("loki_query_range", lines)) {
		t.Error("a delegate's log lines are the parent's evidence")
	}
	if MemoSawLogLines(memo("k8s_list_events", lines)) {
		t.Error("a non-log tool is not log evidence, however long")
	}
	if MemoSawLogLines(memo("loki_query_range", `{"streams":[],"noLogLines":true,"note":"x"}`)) || MemoSawLogLines(nil) {
		t.Error("empty is not evidence")
	}
	if MemoSawLogLines(map[string]MemoResult{ToolCallKey("k8s_get_pod_logs", nil): MemoValue{Err: errors.New("boom")}}) {
		t.Error("a failed call is not evidence and must not throw")
	}
}

func TestNudgeLostRca(t *testing.T) {
	rca := "*🔴 Severity:* `critical`\n\n*⚡ TL;DR*\n- orders-api is unreadable upstream\n\n*🎯 Root Cause*\norders-api returns 502"
	dump := "Here are the last 10 log lines from the affected pod, as requested:\n\n```\n{\"level\":\"info\"}\n```"
	for name, c := range map[string]struct {
		s    NudgeState
		want bool
	}{
		"the live case":           {NudgeState{ModeAlert, HeldByTools, rca, dump}, true},
		"held by the rca gate":    {NudgeState{ModeAlert, HeldByRCA, rca, dump}, true},
		"an RCA for an RCA":       {NudgeState{ModeAlert, HeldByTools, rca, rca + "\nmore evidence"}, false},
		"nothing to keep":         {NudgeState{ModeAlert, HeldByTools, dump, dump}, false},
		"the zero-evidence nudge": {NudgeState{ModeAlert, HeldByNone, rca, dump}, false},
		"a conversation":          {NudgeState{ModeConversation, HeldByTools, rca, dump}, false},
	} {
		if got := NudgeLostRca(c.s); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
