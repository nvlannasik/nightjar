package budget

import (
	"regexp"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

func user(t string) llm.Message { return llm.Message{Role: "user", Content: llm.Content{Text: t}} }
func asst(t string) llm.Message {
	return llm.Message{Role: "assistant", Content: llm.Content{Blocks: []llm.ContentBlock{{Type: "text", Text: t}}}}
}
func toolUse(id string) llm.Message {
	return llm.Message{Role: "assistant", Content: llm.Content{Blocks: []llm.ContentBlock{{Type: "tool_use", ID: id, Name: "k8s", Input: map[string]any{}}}}}
}
func toolResult(id, c string) llm.Message {
	return llm.Message{Role: "user", Content: llm.Content{Blocks: []llm.ContentBlock{{Type: "tool_result", ToolUseID: id, Content: c}}}}
}

var anyRE = regexp.MustCompile(`(?i)x`)

func skill(name string, size int, always ...bool) *skills.Skill {
	s := &skills.Skill{Name: name, Description: "d", Body: strings.Repeat("b", size), When: anyRE}
	if len(always) > 0 {
		s.When = nil
	}
	return s
}

func names(ss []*skills.Skill) []string {
	out := []string{}
	for _, s := range ss {
		out = append(out, s.Name)
	}
	return out
}

func eq[T comparable](t *testing.T, got, want T, msg string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %v, want %v", msg, got, want)
	}
}

func eqStrs(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestEstimateIsPessimistic(t *testing.T) {
	eq(t, EstimateTokens("abcdef"), 2, "abcdef")
	eq(t, CharsPerToken, 3, "chars per token")
	if EstimateTokens(strings.Repeat("x", 1200)) < 1200/4 {
		t.Error("under-estimates")
	}
	if !(EstimateTokens(strings.Repeat("x", 100)) < EstimateTokens(strings.Repeat("x", 200))) {
		t.Error("not monotonic")
	}
}

func TestEstimateMessageCountsBlocks(t *testing.T) {
	m := llm.Message{Role: "user", Content: llm.Content{Blocks: []llm.ContentBlock{
		{Type: "text", Text: "abc"}, {Type: "tool_result", ToolUseID: "1", Content: "defghi"}}}}
	eq(t, EstimateMessage(m), EstimateTokens("abc")+EstimateTokens("defghi"), "blocks")
	// tool_use: name + JSON input, no HTML escaping, empty object still counts "{}"
	u := llm.Message{Role: "assistant", Content: llm.Content{Blocks: []llm.ContentBlock{{Type: "tool_use", Name: "k", Input: map[string]any{"q": "a<b"}}}}}
	eq(t, EstimateMessage(u), EstimateTokens(`k{"q":"a<b"}`), "tool_use input")
}

// Emoji, CJK and accented text measured in UTF-16 units, as JS .length. Expected values come
// from the TS fitToBudget/estimateTokens on the same fixtures.
func TestBudgetCountsUTF16(t *testing.T) {
	for s, want := range map[string]int{"😀😀😀": 2, "日本語日本語": 2, "café": 2, "a😀": 1} {
		eq(t, EstimateTokens(s), want, s)
	}
	// 150 emoji = 300 units = 100 tokens; first+last cost 2 each. TS keeps the middle at 104, not 103.
	h := []llm.Message{user("first"), {Role: "assistant", Content: llm.Content{Text: strings.Repeat("😀", 150)}}, user("last")}
	eq(t, EstimateMessage(h[1]), 100, "emoji message")
	for av, want := range map[int]int{102: 2, 103: 2, 104: 3, 105: 3} {
		eq(t, len(FitToBudget(h, nil, av).History), want, "available")
	}
}

func TestFitEverythingFits(t *testing.T) {
	h := []llm.Message{user("a"), asst("b"), user("c")}
	r := FitToBudget(h, []*skills.Skill{skill("s", 30)}, 10_000)
	eq(t, len(r.History), 3, "history")
	eq(t, len(r.Skills), 1, "skills")
	eq(t, len(r.SkillsDropped), 0, "dropped")
	eq(t, r.MessagesDropped, 0, "messages dropped")
}

func TestSkillsGoBeforeHistory(t *testing.T) {
	h := []llm.Message{user(strings.Repeat("a", 300)), asst(strings.Repeat("b", 300)), user(strings.Repeat("c", 300))}
	r := FitToBudget(h, []*skills.Skill{skill("big", 3000)}, 300)
	eqStrs(t, r.SkillsDropped, []string{"big"})
	eq(t, len(r.History), 3, "no message dropped while a skill was droppable")
}

// 105 leaves one of the two affordable after the 4 pinned tokens; whichever is filled first wins.
func TestSkillNeverTakesBudgetAHistoryMessageCouldUse(t *testing.T) {
	h := []llm.Message{user("first"), asst(strings.Repeat("m", 300)), user("last")}
	r := FitToBudget(h, []*skills.Skill{skill("advice", 300)}, 105)
	eq(t, len(r.History), 3, "the middle was traded for a skill")
	eq(t, r.MessagesDropped, 0, "dropped")
	eqStrs(t, r.SkillsDropped, []string{"advice"})
}

func TestAlwaysSkillOutranksAndLargestMatchedDropsFirst(t *testing.T) {
	r := FitToBudget([]llm.Message{user("a")}, []*skills.Skill{skill("matched-big", 300), skill("matched-small", 150), skill("core", 150, true)}, 160)
	eqStrs(t, names(r.Skills), []string{"core", "matched-small"})
	eqStrs(t, r.SkillsDropped, []string{"matched-big"})
}

func TestEmptyHistorySkillsStillMeasured(t *testing.T) {
	r := FitToBudget(nil, []*skills.Skill{skill("big", 3000)}, 10)
	eq(t, len(r.Skills), 0, "skills")
	eqStrs(t, r.SkillsDropped, []string{"big"})
	eq(t, r.MessagesDropped, 0, "dropped")
}

func TestFirstAndLastNeverDropped(t *testing.T) {
	r := FitToBudget([]llm.Message{user("first"), user("mid"), user("last")}, nil, 1)
	eq(t, len(r.History), 2, "len")
	eq(t, r.History[0].Content.Text, "first", "first")
	eq(t, r.History[1].Content.Text, "last", "last")
	eq(t, r.MessagesDropped, 1, "dropped")
}

func TestWindowNeverOpensOnOrphanedToolResult(t *testing.T) {
	h := []llm.Message{user("first"), toolUse("t1"), toolResult("t1", strings.Repeat("z", 900)), asst("summary"), user("last")}
	// 308: the tool_result (300 tokens) fits and its tool_use (2) does not — where the orphan appears.
	r := FitToBudget(h, nil, 308)
	if carriesToolResult(r.History[1]) {
		t.Fatal("the window starts on an orphaned tool_result")
	}
}

func TestFinalToolResultKeepsItsToolUse(t *testing.T) {
	h := []llm.Message{user("first"), asst(strings.Repeat("filler ", 200)), toolUse("t9"), toolResult("t9", "r")}
	r := FitToBudget(h, nil, 4)
	got := []string{}
	for _, m := range r.History {
		if m.Content.Blocks == nil {
			got = append(got, "text")
		} else {
			got = append(got, m.Content.Blocks[0].Type)
		}
	}
	eqStrs(t, got, []string{"text", "tool_use", "tool_result"})
}

func TestSingleMessageHistory(t *testing.T) {
	r := FitToBudget([]llm.Message{user("only")}, nil, 0)
	eq(t, len(r.History), 1, "len")
	eq(t, r.MessagesDropped, 0, "dropped")
}

// JSON.stringify leaves U+2028/9 raw (one unit each); Go writes ` ` (six). A literal backslash-u
// text is not one of them.
func TestJSONUnitsKeepsLineSeparatorsRaw(t *testing.T) {
	for _, c := range []string{"\u2028", "\u2029"} {
		if got := jsonUnits(map[string]any{"k": "a" + c}); got != `{"k":"a`+c+`"}` {
			t.Errorf("%q: got %q", c, got)
		}
	}
	if got := jsonUnits(map[string]any{"k": `\u2028`}); got != `{"k":"\\u2028"}` {
		t.Errorf("literal text changed: %q", got)
	}
}
