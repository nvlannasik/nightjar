package trace

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/llm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// testdata/ts-events.json is an excerpt of a TS-recorded run (replay/cases/alert-cert-healthy-not-renewed).
// The Go recorder must write the same payload keys per kind: the TS dashboard and replay read both.
func TestPayloadShapesEqualTS(t *testing.T) {
	raw, err := os.ReadFile("testdata/ts-events.json")
	if err != nil {
		t.Fatal(err)
	}
	var ts []struct {
		Kind    string         `json:"kind"`
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(raw, &ts); err != nil {
		t.Fatal(err)
	}
	s, r := rec()
	ctx := context.Background()
	r.Start("1.1", map[string]any{"opts": map[string]any{}, "issue": "i", "phase": "p", "tools": []string{}})
	r.Skills("1.1", []string{"a"})
	r.LLM("1.1", llm.Response{Response: wire.Response{StopReason: "end_turn", Usage: &wire.TokenUsage{}, Content: []wire.ContentBlock{{Type: "text", Text: "x"}}}, Backend: "b", Route: "heavy", Model: "m"}, 12)
	r.Tool("1.1", "t", map[string]any{}, "res", nil, 1)
	r.Gate(ctx, "1.1", "log-gap", "nudge", "d", nil)
	r.End("1.1", map[string]any{"ms": 1, "answer": "a", "llmCalls": 1, "toolCalls": 1})
	r.Finish(ctx, "1.1")
	byKind := map[string]Row{}
	for _, row := range s.rows {
		if _, seen := byKind[row.Kind]; !seen {
			byKind[row.Kind] = row
		}
	}
	for _, e := range ts {
		got := keys(byKind[e.Kind].Payload)
		want := keys(e.Payload)
		if e.Kind == "llm" { // `ms` was added after this excerpt was recorded
			want = append(want, "ms")
			sort.Strings(want)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s keys: go %v ts %v", e.Kind, got, want)
		}
	}
	// column-level shape: llm name = backend, tool name = tool, kind/outcome null elsewhere
	if byKind["llm"].Name == nil || *byKind["llm"].Name != "b" || byKind["start"].Name != nil || byKind["end"].Outcome != nil || *byKind["gate"].Outcome != "nudge" {
		t.Fatalf("columns: %+v", byKind)
	}
}

func keys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
