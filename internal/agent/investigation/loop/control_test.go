package loop

import (
	"regexp"
	"strings"
	"testing"
)

func noticeByName(t *testing.T, name string) string {
	t.Helper()
	m := map[string]string{
		"TOOL_BUDGET_NOTICE": ToolBudgetNotice, "ITERATION_CEILING_NOTICE": IterationCeilingNotice, "TIME_BUDGET_NOTICE": TimeBudgetNotice,
		"NO_EVIDENCE_NOTICE": NoEvidenceNotice, "ALERT_IN_SCOPE_NOTICE": AlertInScopeNotice, "FABRICATED_EVIDENCE_NOTICE": FabricatedEvidenceNotice,
		"DELEGATE_BUDGET_NOTICE": DelegateBudgetNotice, "REPEAT_NOTICE": RepeatNotice, "LOG_GAP_NOTICE": LogGapNotice,
		"EVIDENCE_STAMP_PREFIX": EvidenceStampPrefix, "": "",
	}
	s, ok := m[name]
	if !ok {
		t.Fatalf("unknown notice %q", name)
	}
	return s
}

func TestNoticesAreVerbatimTS(t *testing.T) {
	g := loadGolden(t)
	for name, want := range g.Notices {
		if got := noticeByName(t, name); got != want {
			t.Errorf("%s differs from TS:\n got  %q\n want %q", name, got, want)
		}
	}
}

func TestForcedFinalAnswerMatchesTS(t *testing.T) {
	g := loadGolden(t)
	if len(g.Forced) < 100 {
		t.Fatalf("golden too small: %d", len(g.Forced))
	}
	for _, c := range g.Forced {
		max := c.MaxToolRounds
		if max < 0 {
			max = NoToolBudget
		}
		got := ForcedFinalAnswer(ForcedState{ToolRounds: c.ToolRounds, MaxToolRounds: max, Iterations: c.Iterations, MaxIterations: c.MaxIterations, Depth: c.Depth, OutOfTime: c.OutOfTime})
		if want := noticeByName(t, c.Notice); got != want {
			t.Errorf("%+v: got %q want %q", c, got, want)
		}
	}
}

// An alert passes no tool budget, so the iteration ceiling is its only stop and it must leave a turn.
func TestIterationCeilingLeavesOneTurn(t *testing.T) {
	alert := func(it int) string {
		return ForcedFinalAnswer(ForcedState{ToolRounds: it, MaxToolRounds: NoToolBudget, Iterations: it, MaxIterations: MaxIterations})
	}
	if alert(MaxIterations-1) != IterationCeilingNotice || alert(MaxIterations) != IterationCeilingNotice {
		t.Error("the ceiling does not fire at maxIterations-1")
	}
	for i := 1; i <= MaxIterations-2; i++ {
		if alert(i) != "" {
			t.Errorf("forced at iteration %d", i)
		}
	}
}

func TestDepthChecksComeBeforeEveryCeiling(t *testing.T) {
	// A delegate at its tool budget, its iteration ceiling and out of time: always the delegate notice.
	for _, s := range []ForcedState{
		{ToolRounds: 2, MaxToolRounds: 2, Iterations: 1, MaxIterations: 3, Depth: 1},
		{ToolRounds: 0, MaxToolRounds: 2, Iterations: 2, MaxIterations: 3, Depth: 1},
		{ToolRounds: 3, MaxToolRounds: NoToolBudget, Iterations: 3, MaxIterations: MaxIterations, Depth: 1, OutOfTime: true},
	} {
		if got := ForcedFinalAnswer(s); got != DelegateBudgetNotice {
			t.Errorf("%+v: %q", s, got)
		}
	}
	if ForcedFinalAnswer(ForcedState{ToolRounds: 1, MaxToolRounds: 2, Iterations: 0, MaxIterations: 3, Depth: 1}) != "" {
		t.Error("a delegate with budget left was forced")
	}
}

func TestCeilingOrderToolBudgetThenIterationsThenClock(t *testing.T) {
	both := ForcedState{ToolRounds: 2, MaxToolRounds: 2, Iterations: MaxIterations - 1, MaxIterations: MaxIterations, OutOfTime: true}
	if ForcedFinalAnswer(both) != ToolBudgetNotice {
		t.Error("tool budget must win: it carries conversation mode's format rule")
	}
	both.MaxToolRounds = NoToolBudget
	if ForcedFinalAnswer(both) != IterationCeilingNotice {
		t.Error("a countable ceiling outranks the clock")
	}
}

func TestNoticesSayWhatTheLoopDependsOn(t *testing.T) {
	for _, n := range []string{ToolBudgetNotice, IterationCeilingNotice, TimeBudgetNotice, DelegateBudgetNotice} {
		if !regexp.MustCompile(`(?i)tool calls are disabled`).MatchString(n) || !regexp.MustCompile(`(?i)answer now|final answer|report now`).MatchString(n) {
			t.Errorf("notice lacks its contract: %q", n)
		}
	}
	if strings.Contains(IterationCeilingNotice, "do NOT use the RCA") || !strings.Contains(ToolBudgetNotice, "do NOT use the RCA") {
		t.Error("format rule on the wrong ceiling")
	}
	body := func(n string) string { return regexp.MustCompile(`^\[[A-Z ]+ REACHED — `).ReplaceAllString(n, "") }
	if body(TimeBudgetNotice) != body(IterationCeilingNotice) || TimeBudgetNotice == IterationCeilingNotice {
		t.Error("the two ceilings must share one instruction and differ in the reason")
	}
	for _, v := range []string{"SUPPORTED", "CONTRADICTED", "UNPROVEN"} {
		if !strings.Contains(DelegateBudgetNotice, v) {
			t.Errorf("delegate notice does not restate %s", v)
		}
	}
}

func TestNoToolRoundLeft(t *testing.T) {
	for _, c := range []struct {
		off     bool
		it, max int
		want    bool
	}{{false, 2, 3, true}, {false, 1, 3, false}, {true, 1, 3, true}} {
		if got := NoToolRoundLeft(c.off, c.it, c.max); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

func TestNeedsEvidence(t *testing.T) {
	base := NeedsEvidenceState{Mode: ModeAlert}
	with := func(f func(*NeedsEvidenceState)) NeedsEvidenceState { s := base; f(&s); return s }
	for name, c := range map[string]struct {
		s    NeedsEvidenceState
		want bool
	}{
		"alert, no tool":       {base, true},
		"alert, a round":       {with(func(s *NeedsEvidenceState) { s.ToolRounds = 1 }), false},
		"conversation":         {with(func(s *NeedsEvidenceState) { s.Mode = ModeConversation }), false},
		"investigation":        {with(func(s *NeedsEvidenceState) { s.Mode = ModeInvestigation }), false},
		"spent":                {with(func(s *NeedsEvidenceState) { s.Nudged = true }), false},
		"tools off":            {with(func(s *NeedsEvidenceState) { s.ToolsDisabled = true }), false},
		"fabricated, no tools": {with(func(s *NeedsEvidenceState) { s.Mode, s.Answer = ModeConversation, "using `bench-api` here" }), true},
		"fabricated, a round": {with(func(s *NeedsEvidenceState) {
			s.Mode, s.ToolRounds, s.Answer = ModeConversation, 1, "using `bench-api` here"
		}), false},
		"correct refusal": {with(func(s *NeedsEvidenceState) { s.Mode, s.Answer = ModeConversation, "That's outside what I do" }), false},
	} {
		if got := NeedsEvidence(c.s); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestFabricatesEvidenceMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).Fabricates {
		if got := FabricatesEvidence(c.Answer); got != c.Fabricates {
			t.Errorf("%.60q: got %v want %v", c.Answer, got, c.Fabricates)
		}
	}
}

func TestDeclinesAlertMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).Declines {
		if got := DeclinesAlert(RunMode(c.Mode), c.Answer); got != c.Declines {
			t.Errorf("%s %.50q: got %v want %v", c.Mode, c.Answer, got, c.Declines)
		}
	}
	for _, c := range loadGolden(t).Fallback {
		if got := AlertDeclinedFallback(c.Rounds); got != c.Out {
			t.Errorf("fallback(%d) = %q", c.Rounds, got)
		}
	}
}

func TestRunModes(t *testing.T) {
	if len(RunModes) != 3 || ModeTag(ModeAlert) != "[mode:alert]" || ModeTag(ModeConversation) != "[mode:conversation]" {
		t.Errorf("%v %s", RunModes, ModeTag(ModeAlert))
	}
}
