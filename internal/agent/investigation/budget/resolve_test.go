package budget

import (
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/llm"
)

func reg(b ...llm.Spec) *llm.Registry { return &llm.Registry{Backends: b} }

func TestWindowOfDefaultsByKind(t *testing.T) {
	eq(t, WindowOf(llm.Spec{Name: "a", Kind: "claude"}), 200_000, "claude")
	eq(t, WindowOf(llm.Spec{Name: "b", Kind: "openai-compatible"}), 128_000, "openai")
	eq(t, WindowOf(llm.Spec{Name: "c", Kind: "private-llm"}), 32_000, "private")
	eq(t, WindowOf(llm.Spec{Name: "d", Kind: "private-llm", ContextTokens: 65_536}), 65_536, "explicit")
}

func TestBudgetIsSmallestWindow(t *testing.T) {
	b := ResolveBudget(reg(llm.Spec{Name: "heavy", Kind: "claude"}, llm.Spec{Name: "light", Kind: "private-llm"}), "router", 8096)
	eq(t, b.ContextTokens, 32_000, "window")
	eq(t, b.ReserveTokens, 8096+1024, "reserve")
}

func TestNoRegistrySingleKindDecides(t *testing.T) {
	eq(t, ResolveBudget(nil, "claude", 8096).ContextTokens, 200_000, "claude")
}

func TestRouterWithoutRegistryCollapsesTo32k(t *testing.T) {
	const overhead = 7_528
	b := ResolveBudget(nil, "router", 8096)
	eq(t, b.ContextTokens, 32_000, "floor")
	if err := ResolveBudget(nil, "router", 23_448).Validate(overhead); err == nil || !strings.Contains(err.Error(), `backend "router"`) {
		t.Fatalf("err = %v", err)
	}
	two := reg(llm.Spec{Name: "sonnet", Kind: "claude"}, llm.Spec{Name: "chatgpt", Kind: "openai-compatible"})
	eq(t, ResolveBudget(two, "router", 23_448).ContextTokens, 128_000, "with registry")
}

func TestValidateNamesTheTinyBackend(t *testing.T) {
	b := ResolveBudget(reg(llm.Spec{Name: "tiny", Kind: "private-llm", ContextTokens: 9_000}), "router", 8096)
	err := b.Validate(12_000)
	if err == nil || !strings.Contains(err.Error(), `backend "tiny" has a 9000-token window, which leaves no room`) {
		t.Fatalf("err = %v", err)
	}
	if ResolveBudget(reg(llm.Spec{Name: "ok", Kind: "claude"}), "router", 8096).Validate(100) != nil {
		t.Fatal("a roomy budget must validate")
	}
}

func TestOutputOf(t *testing.T) {
	eq(t, OutputOf(llm.Spec{Kind: "claude"}, 8096), 8096, "global")
	eq(t, OutputOf(llm.Spec{Kind: "private-llm", MaxTokens: 16_384}, 8096), 16_384, "explicit")
}

func TestReserveIsLargestOutput(t *testing.T) {
	b := ResolveBudget(reg(llm.Spec{Name: "fast", Kind: "claude"},
		llm.Spec{Name: "worker", Kind: "private-llm", ContextTokens: 128_000, MaxTokens: 16_384}), "router", 8096)
	eq(t, b.ReserveTokens, 16_384+1024, "reserve")
}

func TestSmallestWindowAndLargestOutputFromDifferentBackends(t *testing.T) {
	b := ResolveBudget(reg(llm.Spec{Name: "small-window", Kind: "private-llm", ContextTokens: 32_000},
		llm.Spec{Name: "loud", Kind: "claude", MaxTokens: 16_384}), "router", 8096)
	eq(t, b.ContextTokens, 32_000, "window")
	eq(t, b.ReserveTokens, 16_384+1024, "reserve")
}

func TestValidateNamesGreedyBackend(t *testing.T) {
	b := ResolveBudget(reg(llm.Spec{Name: "tiny", Kind: "private-llm"}, llm.Spec{Name: "greedy", Kind: "claude", MaxTokens: 30_000}), "router", 8096)
	if err := b.Validate(5_000); err == nil || !strings.Contains(err.Error(), `backend "greedy" may emit 30000 output tokens`) {
		t.Fatalf("err = %v", err)
	}
}
