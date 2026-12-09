package loop

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

type keyCase struct {
	Source string          `json:"source"`
	Name   string          `json:"name"`
	Input  json.RawMessage `json:"input"`
	Key    string          `json:"key"`
}

// The proof that ToolCallKey is byte-equal to TS: every tool call of the six replay traces, plus the
// edge cases (integer-like keys, astral keys, number formatting, escapes) where Go and JS differ.
func TestToolCallKeyByteEqualToTS(t *testing.T) {
	b, err := os.ReadFile("testdata/tool_keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []keyCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	g := loadGolden(t)
	if len(cases) != g.KeyCount || g.TraceCount < 70 {
		t.Fatalf("golden is %d keys (%d from traces)", len(cases), g.TraceCount)
	}
	from := map[string]int{}
	for _, c := range cases {
		from[c.Source]++
		var in map[string]any
		if err := json.Unmarshal(c.Input, &in); err != nil {
			t.Fatal(err)
		}
		if got := ToolCallKey(c.Name, in); got != c.Key {
			t.Errorf("%s %s:\n got  %q\n want %q", c.Source, c.Name, got, c.Key)
		}
	}
	if len(from) != 7 { // six replay cases + synthetic
		t.Errorf("sources: %v", from)
	}
}

func key(in map[string]any) string { return ToolCallKey("k8s_list_events", in) }

func TestToolCallKeyIdentity(t *testing.T) {
	same := func(a, b map[string]any, msg string) {
		t.Helper()
		if key(a) != key(b) {
			t.Error(msg)
		}
	}
	differ := func(a, b map[string]any, msg string) {
		t.Helper()
		if key(a) == key(b) {
			t.Error(msg)
		}
	}
	same(map[string]any{"start": 1788487759.0}, map[string]any{"start": "1788487759"}, "a quoted number is the same call")
	same(map[string]any{"a": map[string]any{"y": 1.0, "x": 2.0}}, map[string]any{"a": map[string]any{"x": 2.0, "y": 1.0}}, "nested order")
	differ(map[string]any{"s": 180.0}, map[string]any{"s": 1800.0}, "a wider window")
	differ(map[string]any{"a": `1","b":"2`}, map[string]any{"a": 1.0, "b": 2.0}, "a crafted string collided")
	same(map[string]any{"a": 1.0, "b": nil}, map[string]any{"a": 1.0, "b": nil}, "")
	differ(map[string]any{"a": 1.0, "b": nil}, map[string]any{"a": 1.0}, "a null argument is still an argument")
	differ(map[string]any{"p": []any{"a", "b"}}, map[string]any{"p": []any{"b", "a"}}, "array order")
	same(map[string]any{"pod": "x", "tail_lines": 200.0}, map[string]any{"pod": "x", "tail_lines": 10.0, "since_seconds": 5.0, "limit": 1.0}, "window params are not identity")
	if ToolCallKey("a", map[string]any{"ns": "a"}) == ToolCallKey("b", map[string]any{"ns": "a"}) {
		t.Error("the tool name is identity")
	}
	if ToolCallKey("t", nil) != "t\x00{}" {
		t.Errorf("%q", ToolCallKey("t", nil))
	}
}

func TestWindowsCoverNarrowerNotWider(t *testing.T) {
	w := func(in map[string]any) []float64 { return WindowOf(in) }
	for _, c := range []struct {
		cached, asked map[string]any
		want          bool
	}{
		{map[string]any{"tail_lines": 200.0}, map[string]any{"tail_lines": 10.0}, true},
		{map[string]any{"tail_lines": 10.0}, map[string]any{"tail_lines": 200.0}, false},
		{map[string]any{"tail_lines": 200.0}, map[string]any{"tail_lines": 100.0, "since_seconds": 3600.0}, false},
		{map[string]any{"tail_lines": 200.0, "since_seconds": 3600.0}, map[string]any{"tail_lines": 100.0, "since_seconds": 600.0}, true},
		{map[string]any{"tail_lines": 50.0}, map[string]any{}, true},
	} {
		if got := MemoCovers(w(c.cached), w(c.asked)); got != c.want {
			t.Errorf("%v covers %v: %v", c.cached, c.asked, got)
		}
	}
	if !MemoCovers(nil, []float64{0, 0}) || MemoCovers(nil, []float64{1}) {
		t.Error("a missing cached dimension is 0")
	}
}

func TestWindowOfMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).Windows {
		got := WindowOf(c.Input)
		if len(got) != 3 {
			t.Fatalf("%v", got)
		}
		for i := range got {
			if math.Abs(got[i]-c.Window[i]) > 0 {
				t.Errorf("%v: got %v want %v", c.Input, got, c.Window)
			}
		}
	}
}

func TestPlaceholderInMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).Placeholder {
		got, ok := PlaceholderIn(c.Input)
		if (c.Hit == nil) == ok || (c.Hit != nil && got != *c.Hit) {
			t.Errorf("%v: got %q,%v want %v", c.Input, got, ok, c.Hit)
		}
	}
}

func TestPlaceholderRefusalMatchesTS(t *testing.T) {
	for _, c := range loadGolden(t).Refusal {
		if got := PlaceholderRefusal(c.Hit, c.Ns); got != c.Out {
			t.Errorf("(%q,%q):\n got  %q\n want %q", c.Hit, c.Ns, got, c.Out)
		}
	}
}

// The live 2026-09-22 calls: the model sent the prompt's example namespace as a value.
func TestPlaceholderRealCalls(t *testing.T) {
	for in, want := range map[string]string{`{namespace="X"} |~ "timeout"`: `="X"`, `{"x"} | service = "Y"`: `= "Y"`} {
		if got, _ := PlaceholderIn(map[string]any{"query": in}); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	for _, ok := range []map[string]any{{"namespace": "sample-apps"}, {"query": `{namespace="payments", app="api"} |= "X-Request-Id"`}, {"limit": 20.0}} {
		if h, found := PlaceholderIn(ok); found {
			t.Errorf("%v flagged %q", ok, h)
		}
	}
}
