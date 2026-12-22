package topology

import (
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/llm"
)

func tool(name, desc string) llm.ToolDefinition {
	return llm.ToolDefinition{Name: name, Description: desc}
}

func famNames(f []Capability) [][]string {
	var out [][]string
	for _, c := range f {
		row := []string{c.Name}
		for _, t := range c.Tools {
			row = append(row, t.Name)
		}
		out = append(out, row)
	}
	return out
}

func eq(a, b [][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.Join(a[i], ",") != strings.Join(b[i], ",") {
			return false
		}
	}
	return true
}

// The grouping is the prefix before the first underscore and nothing else: a domain the server grows
// tomorrow shows up on its own, where a table would bucket it as "other" and look fine.
func TestFamiliesGroupByPrefix(t *testing.T) {
	got := famNames(Families([]llm.ToolDefinition{tool("k8s_list_pods", ""), tool("k8s_get_logs", ""), tool("k8s_describe", ""),
		tool("prometheus_query", ""), tool("prometheus_range", ""), tool("loki_query_range", "")}))
	want := [][]string{{"k8s", "k8s_describe", "k8s_get_logs", "k8s_list_pods"}, {"prometheus", "prometheus_query", "prometheus_range"}, {"loki", "loki_query_range"}}
	if !eq(got, want) {
		t.Fatalf("got %v", got)
	}
}

// The agent's own gate is description.startsWith("[WRITE]"); a tool with no description is not a write.
func TestFamiliesMarkWrites(t *testing.T) {
	f := Families([]llm.ToolDefinition{tool("k8s_list_pods", "List pods in a namespace."), tool("k8s_restart_deployment", "[WRITE] Restart a deployment."), tool("k8s_scale", "")})
	ts := f[0].Tools
	if len(ts) != 3 || ts[0].Name != "k8s_list_pods" || ts[0].Write || *ts[0].Summary != "List pods in a namespace." {
		t.Errorf("read tool: %+v", ts[0])
	}
	if !ts[1].Write || *ts[1].Summary != "Restart a deployment." {
		t.Errorf("write tool: %+v", ts[1])
	}
	if ts[2].Write || ts[2].Summary != nil {
		t.Errorf("no description: %+v", ts[2])
	}
}

func TestSummaryIsTheFirstSentenceCapped(t *testing.T) {
	long := strings.Repeat("x", 200)
	f := Families([]llm.ToolDefinition{tool("a_one", "First one.  Second one."), tool("a_two", long), tool("a_three", "  \n ")})
	got := map[string]*string{}
	for _, tl := range f[0].Tools {
		got[tl.Name] = tl.Summary
	}
	if *got["a_one"] != "First one." {
		t.Errorf("a_one: %q", *got["a_one"])
	}
	if s := *got["a_two"]; len([]rune(s)) != 158 || !strings.HasSuffix(s, "…") {
		t.Errorf("a_two: %d runes", len([]rune(s)))
	}
	if got["a_three"] != nil {
		t.Errorf("a_three: %q", *got["a_three"])
	}
}

// By prefix they would make five families of one or two; they are one thing, the agent's reach into hosts.
func TestTheAgentsOwnToolsAreOneFamily(t *testing.T) {
	f := Families([]llm.ToolDefinition{tool("node_host_snapshot", "Host-level view."), tool("vm_restart_service", "[WRITE] Restart."), tool("control_plane_balance", ""),
		tool("node_host_history", ""), tool("node_journal", ""), tool("loki_query", "q")})
	if len(f) != 2 || f[0].Name != "agent" || len(f[0].Tools) != 5 || f[1].Name != "loki" {
		t.Fatalf("%v", famNames(f))
	}
}

// Size then name, so two renders of one server do not reshuffle; a name with no prefix is its own family.
func TestFamiliesSortAndNoPrefix(t *testing.T) {
	got := famNames(Families([]llm.ToolDefinition{tool("zebra_a", ""), tool("alpha_a", ""), tool("ping", ""), tool("_private", "")}))
	want := [][]string{{"_private", "_private"}, {"alpha", "alpha_a"}, {"ping", "ping"}, {"zebra", "zebra_a"}}
	if !eq(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestNoToolsIsNoFamilies(t *testing.T) {
	if f := Families(nil); f == nil || len(f) != 0 {
		t.Fatalf("got %#v, want an empty non-nil list", f)
	}
}

func nilTools(ts ...llm.ToolDefinition) []llm.ToolDefinition { return ts }
