package budget

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

func TestCompactUnderCapIdentical(t *testing.T) {
	j := `{"pods":[{"name":"api-7f","restarts":12}]}`
	eq(t, CompactToolResult(j), j, "identical")
}

func TestCompactCollapsesRun(t *testing.T) {
	lines := make([]string, 400)
	for i := range lines {
		lines[i] = fmt.Sprintf("2026-08-12T14:0%d:11Z ERROR connection refused to db:5432", i%10)
	}
	log := strings.Join(lines, "\n")
	out := CompactToolResult(log)
	if len(out) >= MaxToolResultChars || !strings.Contains(out, "connection refused to db:5432") || !strings.Contains(out, "... ×399 more like this") {
		t.Fatalf("got %q", out)
	}
}

func padEnd(s, fill string, n int) string {
	for jsstr.Len16(s) < n {
		s += fill
	}
	return s[:len(s)-(jsstr.Len16(s)-n)]
}

func TestCompactKeepsSeparatedRunsSeparate(t *testing.T) {
	e := "ERROR connection refused"
	log := strings.Join(append(append(rep(e, 5), "INFO recovered, serving traffic"), rep(e, 5)...), "\n")
	out := CompactToolResult(padEnd(log, "\nINFO tail line", MaxToolResultChars+1))
	eq(t, strings.Count(out, e), 2, "runs")
}

func rep(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}

func TestCompactLeavesShortRunAlone(t *testing.T) {
	out := CompactToolResult(padEnd("a\na\nb", "\nc", MaxToolResultChars+1))
	if !strings.HasPrefix(out, "a\na\nb") {
		t.Fatalf("got %q", out[:20])
	}
}

const alpha = "abcdefghijklmnopqrstuvwxyz"

func word(i int) string {
	return string([]byte{alpha[i%26], alpha[i/26%26], alpha[i/676%26]})
}

func TestCompactHeadAndTailSurvive(t *testing.T) {
	lines := make([]string, 3000)
	for i := range lines {
		lines[i] = "line " + word(i) + " unique content " + strings.Repeat("x", 20)
	}
	out := CompactToolResult(strings.Join(lines, "\n"))
	if strings.Contains(out, "more like this") || !strings.HasPrefix(out, "line aaa ") ||
		!regexp.MustCompile(`\.\.\.\[truncated \d+ chars\]\.\.\.`).MatchString(out) ||
		!strings.HasSuffix(strings.TrimRight(out, " \n"), strings.Repeat("x", 20)) {
		t.Fatalf("head/tail lost: %q", out[:80])
	}
	if jsstr.Len16(out) > MaxToolResultChars {
		t.Fatalf("over cap: %d", jsstr.Len16(out))
	}
}

// Expected values are the TS compactToolResult's on the same fixtures.
func TestCompactCutsLikeJS(t *testing.T) {
	// Emoji/CJK/accent lines, all distinct: no collapse, truncated at the UTF-16 cap.
	lines := make([]string, 2000)
	for i := range lines {
		lines[i] = "line " + word(i) + " 😀 café 日本語 ok"
	}
	emo := strings.Join(lines, "\n")
	eq(t, jsstr.Len16(emo), 47999, "fixture length")
	out := CompactToolResult(emo)
	eq(t, jsstr.Len16(out), 7999, "TS output length")
	if !strings.Contains(out, "[truncated 40031 chars]") || !strings.HasPrefix(out, "line aaa 😀 café 日本語 ok\nline baa 😀 café 日本語 ok\nline caa 😀 ") {
		t.Fatalf("notice/head differ: %q", out[:60])
	}
}

func TestCompactUTF16Cap(t *testing.T) {
	// 4000 emoji = 8000 units: exactly the cap, untouched. 4001 = 8002 units but only 4001 runes.
	e4000 := strings.Repeat("😀", 4000)
	eq(t, CompactToolResult(e4000), e4000, "4000 emoji untouched")
	// TS: 7998 (half=3985 cuts inside a pair twice, leaving lone surrogates); Go drops both halves of the pairs.
	eq(t, jsstr.Len16(CompactToolResult(strings.Repeat("😀", 4001))), 7996, "4001 emoji (TS 7998, divergence)")
	// 3000 identical CJK/emoji lines collapse (TS: one line and a count).
	cjk := strings.Join(rep("错误 connection refused café 😀", 3000), "\n")
	eq(t, CompactToolResult(cjk), "错误 connection refused café 😀\n... ×2999 more like this", "collapse")
}

// The recorded divergence: "a" + 5000 emoji. TS cuts the head inside a pair (a lone surrogate,
// 7998 units, printed count 2033); Go cuts before the pair (7997 units, true count 2034).
func TestCompactSurrogateSplitDivergence(t *testing.T) {
	out := CompactToolResult("a" + strings.Repeat("😀", 5000))
	eq(t, jsstr.Len16(out), 7997, "one unit shorter than TS")
	if !strings.Contains(out, "[truncated 2034 chars]") {
		t.Fatalf("count: %q", out[3980:4030])
	}
	if !strings.HasSuffix(out, "😀") || strings.ContainsRune(out, '�') {
		t.Fatal("a split rune leaked")
	}
}

func TestSanitizeContentBlocks(t *testing.T) {
	long := strings.Join(rep("ERROR connection refused", 400), "\n")
	in := []llm.ContentBlock{{Type: "text", Text: "hello"}, {Type: "tool_result", ToolUseID: "1", Content: long}}
	out := SanitizeContentBlocks(in)
	if out[0].Text != "hello" || out[0].Type != "text" {
		t.Fatal("text block changed")
	}
	if len(out[1].Content) >= len(long) || !strings.Contains(out[1].Content, "more like this") {
		t.Fatal("not compacted")
	}
	eq(t, in[1].Content, long, "input unmodified")
}
