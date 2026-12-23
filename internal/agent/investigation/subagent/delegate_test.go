package subagent

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

func cfg(over ...func(*config.Subagents)) config.Subagents {
	c := config.Subagents{Enabled: true, MaxFanout: 3, ToolRounds: 3, MaxIterations: 5}
	for _, f := range over {
		f(&c)
	}
	return c
}

func tools() []wire.ToolDefinition {
	return []wire.ToolDefinition{{Name: "k8s_list_pods", Description: "list pods"}, {Name: "loki_query", Description: "query logs"}}
}

func call(id string, hyp any) wire.ContentBlock {
	in := map[string]any{}
	if hyp != nil {
		in["hypothesis"] = hyp
	}
	return wire.ContentBlock{Type: "tool_use", ID: id, Name: DelegateTool, Input: in}
}

// golden is what the TS module produced (scratch generator, never committed): the expected values.
type golden struct {
	Marker string
	Tool   struct {
		Name, Description string
		InputSchema       json.RawMessage
	}
	Hint2, Hint5 string
	Cap          []struct {
		ToolUseID string `json:"tool_use_id"`
		Content   string
	}
	Hyp []string
}

func load(t *testing.T) golden {
	t.Helper()
	b, err := os.ReadFile("testdata/ts_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestTextsAreVerbatimTS(t *testing.T) {
	g := load(t)
	if DelegateMarker != g.Marker {
		t.Errorf("marker differs:\n%s\n%s", DelegateMarker, g.Marker)
	}
	d := DelegateToolDef(cfg())
	if d.Name != g.Tool.Name || d.Description != g.Tool.Description {
		t.Errorf("tool differs:\n%s\n%s", d.Description, g.Tool.Description)
	}
	var got, want any
	_ = json.Unmarshal(d.InputSchema, &got)
	_ = json.Unmarshal(g.Tool.InputSchema, &want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("schema differs: %s", d.InputSchema)
	}
	if h := DelegationHint(&Subjects{"service", []string{"checkout-gateway", "storefront"}}, cfg()); h != g.Hint2 {
		t.Errorf("hint differs:\n%s\n%s", h, g.Hint2)
	}
	five := &Subjects{"service", []string{"a-svc", "b-svc", "c-svc", "d-svc", "e-svc"}}
	if h := DelegationHint(five, cfg()); h != g.Hint5 {
		t.Errorf("hint5 differs:\n%s\n%s", h, g.Hint5)
	}
	_, ref := CapFanout([]wire.ContentBlock{call("1", "a"), call("2", "b"), call("3", "c"), call("4", "d"), call("5", "e")}, 3)
	if len(ref) != len(g.Cap) {
		t.Fatalf("%d refusals, want %d", len(ref), len(g.Cap))
	}
	for n, r := range ref {
		if r.ToolUseID != g.Cap[n].ToolUseID || r.Content != g.Cap[n].Content || r.Type != "tool_result" {
			t.Errorf("refusal %d: %+v want %+v", n, r, g.Cap[n])
		}
	}
	in := []wire.ContentBlock{call("x", "  a  "), call("x", nil), call("x", float64(5))}
	for n, c := range in {
		if got := HypothesisOf(c); got != g.Hyp[n] {
			t.Errorf("hypothesis %d = %q, want %q", n, got, g.Hyp[n])
		}
	}
}

// OFF leaves the tools array untouched, not merely unusable.
func TestOffLeavesTheToolsUntouched(t *testing.T) {
	got := WithDelegateTool(tools(), cfg(func(c *config.Subagents) { c.Enabled = false }), 0, NoToolBudget)
	if !reflect.DeepEqual(got, tools()) {
		t.Error("tools changed with the flag off")
	}
}

func TestOnOffersTheToolToTheLead(t *testing.T) {
	in := tools()
	got := WithDelegateTool(in, cfg(), 0, NoToolBudget)
	if len(got) != len(in)+1 || got[len(got)-1].Name != DelegateTool {
		t.Fatalf("got %d tools", len(got))
	}
	if len(in) != 2 {
		t.Error("the caller's slice grew")
	}
}

func TestAFiniteToolBudgetIsNotOfferedDelegation(t *testing.T) {
	if got := WithDelegateTool(tools(), cfg(), 0, 2); len(got) != 2 {
		t.Error("conversation mode was offered the tool")
	}
	if OffersDelegation(0, 2) || OffersDelegation(0, 1) || !OffersDelegation(0, NoToolBudget) {
		t.Error("OffersDelegation wrong for a finite budget")
	}
}

func TestADelegateIsNeverOfferedTheTool(t *testing.T) {
	if got := WithDelegateTool(tools(), cfg(), 1, 3); len(got) != 2 {
		t.Error("a delegate was offered the tool")
	}
	if OffersDelegation(1, NoToolBudget) {
		t.Error("an unlimited delegate was offered delegation")
	}
}

func TestToolDescriptionNamesTheFanoutCap(t *testing.T) {
	d := WithDelegateTool(tools(), cfg(func(c *config.Subagents) { c.MaxFanout = 2 }), 0, NoToolBudget)
	if !strings.Contains(d[len(d)-1].Description, "up to 2 run in parallel") {
		t.Error("cap not in the description")
	}
}

func TestFanoutPastTheCapIsRefusedWithAResultPerCall(t *testing.T) {
	calls := []wire.ContentBlock{call("1", "a"), call("2", "b"), call("3", "c"), call("4", "d"), call("5", "e")}
	run, ref := CapFanout(calls, 3)
	if len(run) != 3 || len(ref) != 2 || len(run)+len(ref) != len(calls) {
		t.Fatalf("run %d refusals %d", len(run), len(ref))
	}
	if ref[0].ToolUseID != "4" || ref[1].ToolUseID != "5" || !strings.HasPrefix(ref[0].Content, "Error: at most 3 hypotheses") {
		t.Errorf("refusals %+v", ref)
	}
	if run, ref := CapFanout(calls[:2], 3); len(run) != 2 || ref != nil {
		t.Error("at or under the cap refuses nothing")
	}
	if run, ref := CapFanout(calls[:2], 0); len(run) != 0 || len(ref) != 2 {
		t.Error("a zero cap refuses every call, answered")
	}
}

func TestChildDeadlineLeavesTheParentTimeToAnswer(t *testing.T) {
	p := time.UnixMilli(1_000_000)
	if got := ChildDeadline(p); !got.Equal(p.Add(-60*time.Second)) || ChildDeadlineReserve != 60*time.Second {
		t.Errorf("deadline %v", got)
	}
}

func TestSubThreadIDCarriesItsParents(t *testing.T) {
	if got := SubThreadID("1712345.6789", 1); got != "1712345.6789/sub-1" || !strings.HasPrefix(SubThreadID("1712345.6789", 2), "1712345.6789") {
		t.Errorf("got %q", got)
	}
}

func TestHypothesisBlankReadsAsEmpty(t *testing.T) {
	if HypothesisOf(call("x", nil)) != "" || HypothesisOf(call("x", "   ")) != "" || HypothesisOf(call("x", "  a b  ")) != "a b" {
		t.Error("blank hypothesis")
	}
	if HypothesisOf(wire.ContentBlock{Type: "tool_use"}) != "" {
		t.Error("nil input")
	}
}

func TestMarkerKeepsTheChildOutOfRCAFormat(t *testing.T) {
	if !regexp.MustCompile(`(?i)do NOT use the RCA incident format`).MatchString(DelegateMarker) || !strings.Contains(DelegateMarker, "SUPPORTED, CONTRADICTED or UNPROVEN") {
		t.Error("marker lost its contract")
	}
}

func TestHintNamesTheServicesAndForbidsAssuming(t *testing.T) {
	h := DelegationHint(&Subjects{"service", []string{"checkout-gateway", "storefront"}}, cfg())
	for _, want := range []string{"`checkout-gateway`, `storefront`", "one `delegate_investigation` per service in your FIRST turn (2, in parallel)", "do not assume either", "one cascade or separate incidents"} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestHintNeverAsksForMoreThanTheCap(t *testing.T) {
	h := DelegationHint(&Subjects{"service", []string{"a-svc", "b-svc", "c-svc", "d-svc", "e-svc"}}, cfg())
	if !strings.Contains(h, "(3, in parallel)") || !strings.Contains(h, "and 2 more") || strings.Contains(h, "`d-svc`") {
		t.Errorf("hint %s", h)
	}
}

func TestNoHintWhenDelegationIsNotOnTheTable(t *testing.T) {
	two := &Subjects{"service", []string{"a", "b"}}
	if DelegationHint(two, cfg(func(c *config.Subagents) { c.Enabled = false })) != "" ||
		DelegationHint(&Subjects{"service", []string{"only"}}, cfg()) != "" || DelegationHint(nil, cfg()) != "" {
		t.Error("a hint where there should be none")
	}
}

func TestHintStillWorksWhenTheToolIsAbsent(t *testing.T) {
	if !regexp.MustCompile(`not in your tool list, investigate them\s+yourself`).MatchString(DelegationHint(&Subjects{"service", []string{"a", "b"}}, cfg())) {
		t.Error("hint strands the model")
	}
}

func TestWithoutWritesDropsOnlyTheWriteTools(t *testing.T) {
	in := []wire.ToolDefinition{{Name: "a", Description: "read"}, {Name: "b", Description: "[WRITE] change"}, {Name: "c", Description: "x [WRITE] inside"}}
	got := WithoutWrites(in)
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "c" || len(in) != 3 {
		t.Errorf("%+v (input %d)", got, len(in))
	}
}
