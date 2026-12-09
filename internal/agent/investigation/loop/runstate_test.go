package loop

import (
	"reflect"
	"testing"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

func TestNewRunStateStartsClean(t *testing.T) {
	s := NewRunState(nil)
	if s.Iterations != 0 || s.ToolRounds != 0 || s.TotalToolCalls != 0 || s.ToolsDisabled || s.ScopeNamespaces != nil {
		t.Errorf("%+v", s)
	}
	if s.SawLogLines || s.LogGapNudged || s.ImageGapNudged || s.NoEvidenceNudged || s.RcaGapNudged || s.ScopeDeclineNudged || s.GroundingNudged || s.AdviceNudged {
		t.Error("no nudge is spent at the start")
	}
	if s.HeldBy != "" || s.ToolRoundsAtNudge != -1 || s.PreNudgeSummary != "" {
		t.Errorf("hold slot: %q %d", s.HeldBy, s.ToolRoundsAtNudge)
	}
	if s.GroundingHeld != nil || s.AdviceHeld != nil || s.AdviceFallback != nil || s.LastResponse != nil {
		t.Error("held answers start absent")
	}
	if !reflect.DeepEqual(s.TotalUsage, wire.TokenUsage{}) {
		t.Error("usage starts at zero")
	}
}

func TestHeldByValuesAreTheTSOnes(t *testing.T) {
	if HeldByNone != "" || HeldByTools != "tools" || HeldByRCA != "rca" {
		t.Error("HeldBy is \"\" | \"tools\" | \"rca\"")
	}
}

func TestAddUsage(t *testing.T) {
	got := AddUsage(wire.TokenUsage{InputTokens: 1, OutputTokens: 2, CacheReadTokens: 3, CacheCreationTokens: 4}, wire.TokenUsage{InputTokens: 10, OutputTokens: 20, CacheReadTokens: 30, CacheCreationTokens: 40})
	if got != (wire.TokenUsage{InputTokens: 11, OutputTokens: 22, CacheReadTokens: 33, CacheCreationTokens: 44}) {
		t.Errorf("%+v", got)
	}
}

func TestOptionsDefaults(t *testing.T) {
	var o InvestigateOptions
	if o.EffectiveMode() != ModeAlert || o.EffectiveMaxIterations() != MaxIterations || o.EffectiveMaxToolRounds() != NoToolBudget {
		t.Errorf("%v %d %d", o.EffectiveMode(), o.EffectiveMaxIterations(), o.EffectiveMaxToolRounds())
	}
	two, three := 2, 3
	o = InvestigateOptions{Mode: ModeConversation, MaxToolRounds: &two, MaxIterations: &three}
	if o.EffectiveMode() != ModeConversation || o.EffectiveMaxIterations() != 3 || o.EffectiveMaxToolRounds() != 2 {
		t.Error("explicit options win")
	}
	zero := 0
	if (InvestigateOptions{MaxToolRounds: &zero}).EffectiveMaxToolRounds() != 0 {
		t.Error("an explicit zero is a budget of zero, not unset")
	}
}
