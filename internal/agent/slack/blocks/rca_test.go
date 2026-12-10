package blocks

import (
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

const newFormat = "*🔴 Severity:* `Critical`\n\n*⚡ TL;DR*\n`checkout-gateway` returns 500.\nRoll `orders-api` back now.\n\n" +
	"*⚠️ Impact if Unresolved*\n`1/3 ready`.\n\n*🔧 Recommended Actions*\n1. *Immediate:* roll back\n\n" +
	"*🧭 Runbook*\n1. *Verify:*\n```\nkubectl -n sample-apps get pods\n```\n\n" +
	"*📍 Root Cause*\n1. Checkout returns 500\n2. ← body unparseable\n\n*📊 Evidence*\n• `0/3` ready\n\n" +
	"*🚫 Ruled Out*\n• OOMKill — no restarts in 6h\n\n*📈 Confidence:* `High` — three sources agree"

func sectionTitles(bs []Block) []string {
	var out []string
	for _, b := range bs {
		if b.Type() == "section" {
			text := b[1].Val.(Block)[1].Val.(string)
			out = append(out, strings.SplitN(text, "\n", 2)[0])
		}
	}
	return out
}

// The card opens with what is broken and what to do; the argument behind it goes below.
func TestCardOrderAndDividers(t *testing.T) {
	bs := RcaCard(newFormat, "", "")
	want := []string{"*⚡ TL;DR*", "*⚠️ Impact if Unresolved*", "*🔧 Recommended Actions*", "*🧭 Runbook*", "*📍 Root Cause*", "*📊 Evidence*", "*🚫 Ruled Out*", "*📈 Confidence:* `High` — three sources agree"}
	got := sectionTitles(bs)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("titles\n got %q\nwant %q", got, want)
	}
	// every section is separated from the next by a divider: no two content blocks touch
	for i := 1; i < len(bs); i++ {
		if bs[i].Type() != "divider" && bs[i-1].Type() != "divider" {
			t.Errorf("blocks %d and %d touch with no divider", i-1, i)
		}
	}
}

func TestSectionsDoNotSwallowEachOther(t *testing.T) {
	bs := RcaCard(newFormat, "", "")
	j, _ := JSON(bs)
	if strings.Contains(sectionText(bs, "*⚡ TL;DR*"), "Impact if Unresolved") || strings.Contains(sectionText(bs, "*🔧 Recommended Actions*"), "kubectl") {
		t.Errorf("a section ran past its heading: %s", j)
	}
}

func sectionText(bs []Block, title string) string {
	for _, b := range bs {
		if b.Type() == "section" {
			if text := b[1].Val.(Block)[1].Val.(string); strings.HasPrefix(text, title) {
				return text
			}
		}
	}
	return ""
}

func TestHeaderLevelAndCluster(t *testing.T) {
	const rc = "\n\n*📍 Root Cause*\nX\n\n*📊 Evidence*\nY"
	for in, want := range map[string]string{
		"*🔴 Severity:* `Critical`" + rc: "🔴 Critical Severity Incident",
		"🟠 Severity: High" + rc:         "🟠 High Severity Incident",
		"*🟡 Severity: Medium*" + rc:     "🟡 Medium Severity Incident",
		rc[2:]:                          "⚪ Unknown Severity Incident", // an RCA with no severity line is still a card
		"*🟢 Severity:* `low`" + rc:      "🟢 Low Severity Incident",
	} {
		h := RcaCard(in, "", "")[0]
		if got := h[1].Val.(Block)[1].Val.(string); got != want {
			t.Errorf("header %q, want %q", got, want)
		}
	}
	if h := RcaCard("*🔴 Severity:* `High`"+rc, "", "stg")[0]; !strings.HasSuffix(h[1].Val.(Block)[1].Val.(string), "Incident · ☸ stg") {
		t.Errorf("no cluster badge: %v", h)
	}
}

// Live 2026-09-23 04:41: a 4961-character section, Slack answered `invalid_blocks` for the whole message.
func TestLongSectionIsSplitNotDropped(t *testing.T) {
	var ev []string
	for i := 0; i < 90; i++ {
		ev = append(ev, "• [Fact "+jsstr.NumberString(float64(i))+"] — _prometheus_query_ `sample-apps/checkout-gateway` p99 rose to 1.8s")
	}
	rca := "*🔴 Severity:* `Critical`\n\n*📍 Root Cause*\n1. latency\n\n*📊 Evidence*\n" + strings.Join(ev, "\n") + "\n\n*📈 Confidence:* `High`"
	bs := RcaCard(rca, "", "")
	n := 0
	for _, b := range bs {
		if b.Type() == "section" {
			n++
			if l := jsstr.Len16(b[1].Val.(Block)[1].Val.(string)); l > 3000 {
				t.Errorf("a section is %d chars, Slack refuses over 3000", l)
			}
		}
	}
	if n < 3 {
		t.Errorf("evidence stayed one block (%d sections)", n)
	}
	if j, _ := JSON(bs); !strings.Contains(j, "[Fact 89]") {
		t.Error("the tail of the evidence was dropped")
	}
}

// The footer is its own block: glued onto the text it would land inside Confidence.
func TestFooterIsItsOwnBlock(t *testing.T) {
	rca := "*📍 Root Cause*\nthe thing broke\n\n*📈 Confidence:* `High` — because"
	plain := BuildRcaBlocks(rca, RunFooter{})
	with := BuildRcaBlocks(rca, RunFooter{DurationMs: 3000, Rounds: 2})
	if len(with) != len(plain)+1 || with[len(with)-1].Type() != "context" {
		t.Fatalf("footer: %d vs %d blocks", len(with), len(plain))
	}
	if j, _ := JSON(plain); strings.Contains(j, "⏱") {
		t.Error("a card without meta carries a footer")
	}
	if j, _ := JSON(with[len(with)-1]); j != `{"type":"context","elements":[{"type":"mrkdwn","text":"⏱ 3.0s · 2 rounds"}]}` {
		t.Errorf("context block: %s", j)
	}
}

// An answer with nothing to parse comes back as plain sections, and the footer is dropped with it (as TS).
func TestNothingParsedFallsBackToRawText(t *testing.T) {
	bs := RcaCard("just text, **bold**", "⏱ 1s", "stg")
	if j, _ := JSON(bs); j != `[{"type":"section","text":{"type":"mrkdwn","text":"just text, *bold*"}}]` {
		t.Errorf("fallback: %s", j)
	}
}

func TestBlockJSONKeepsOrderAndRawCharacters(t *testing.T) {
	j, err := JSON(Header("a <b> &   \"q\""))
	if err != nil {
		t.Fatal(err)
	}
	if want := "{\"type\":\"header\",\"text\":{\"type\":\"plain_text\",\"text\":\"a <b> &   \\\"q\\\"\",\"emoji\":true}}"; j != want {
		t.Errorf("got %s", j)
	}
}

func TestFormatDurationAndFooter(t *testing.T) {
	for ms, want := range map[float64]string{9400: "9.4s", 9999: "10s", 9949: "9.9s", 101457: "1m 41s", 59000: "59s", 60000: "1m", 3609000: "1h 9s", 3660000: "1h 1m", 0: "0.0s", -5: "0.0s"} {
		if got := FormatDuration(ms); got != want {
			t.Errorf("FormatDuration(%v) = %q, want %q", ms, got, want)
		}
	}
	f := FormatRunFooter(RunFooter{DurationMs: 12340, Rounds: 2, ToolCalls: 3, Backend: "private-llm-chatgpt", Model: "gpt-5-nano-2025-08-07", Route: "light"})
	if want := "⏱ 12s · 🧠 private-llm-chatgpt (gpt-5-nano-2025-08-07) · light · 2 rounds · 3 tool calls"; f != want {
		t.Errorf("footer %q, want %q", f, want)
	}
	if f := FormatRunFooter(RunFooter{DurationMs: 1000, Rounds: 1}); f != "⏱ 1.0s · 1 round" {
		t.Errorf("singular, tool-less: %q", f)
	}
	if f := FormatRunFooter(RunFooter{DurationMs: 2000, Rounds: 3, ToolCalls: 4, Cluster: "stg", ViaBridge: true}); !strings.HasSuffix(f, "cluster stg (bridge)") {
		t.Errorf("bridge: %q", f)
	}
}

func TestLeaksRcaStructure(t *testing.T) {
	for in, want := range map[string]bool{
		"Proposed plan\nImmediate: a\nShort-term: b\n⚠️ Impact if Unresolved\nx": true,
		"deployment runs nginx, all pods Ready":                                  false,
		"the root cause was a bad tag; confidence: high":                         false, // one marker alone
		"```\nkubectl rollout restart deployment x -n ns\n```":                   true,
		"helm upgrade x y --reuse-values":                                        true,
		"saya cek pakai kubectl get pods -n ns":                                  false,
	} {
		if got := LeaksRcaStructure(in); got != want {
			t.Errorf("LeaksRcaStructure(%q) = %v", in, got)
		}
	}
}

func TestToMrkdwnFenceAware(t *testing.T) {
	for in, want := range map[string]string{
		"status **replicas=2** ok":                         "status *replicas=2* ok",
		"before **x**\n```\nkeep **raw**\n# c\n```\n### H": "before *x*\n```\nkeep **raw**\n# c\n```\n*H*",
		"the pod is #1 in the queue":                       "the pod is #1 in the queue",
		"#":                                                "#",
		"## The **important** part":                        "*The important part*",
		"x\r\n# crlf\r\ny":                                 "x\r\n*crlf*\r\ny", // `.` and `$` stop at \r in JS
	} {
		if got := ToMrkdwn(in); got != want {
			t.Errorf("ToMrkdwn(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitRebalancesFences(t *testing.T) {
	text := "intro\n```\n" + strings.Repeat("log line\n", 60) + "```\ndone"
	chunks := SplitForSlack(text, 300)
	if len(chunks) < 2 || !strings.HasPrefix(chunks[1], "```") {
		t.Fatalf("%d chunks, second %.20q", len(chunks), chunks[1])
	}
	for _, c := range chunks {
		if strings.Count(c, "```")%2 != 0 {
			t.Errorf("unbalanced fences:\n%s", c)
		}
	}
	// a limit smaller than one rune must not loop
	if got := SplitForSlack("😀😀", 1); len(got) != 2 {
		t.Errorf("tiny limit: %q", got)
	}
}
