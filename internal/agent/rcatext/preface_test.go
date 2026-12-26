package rcatext

import (
	"strings"
	"testing"
	"time"
)

const report = "🔴 *Severity:* High\n\n*📌 TL;DR*\nPods crash.\n\n*🔍 Root Cause*\nOOM.\n\n*💡 Recommended Actions*\n1. Raise the limit.\n"

func TestStripPreface(t *testing.T) {
	for name, c := range map[string]struct {
		in, out string
		cut     int
	}{
		"talk before the severity line":      {"I will look at it now.\n" + report, report, 23},
		"harness echo":                       {"[SOURCE: tool]\n[OUTPUT START]\n[emoji placeholder removed]\n\n" + report, report, 59},
		"a report that starts at once":       {report, report, 0},
		"blank lines only before":            {"\n\n" + report, "\n\n" + report, 0},
		"a notice before talk":               {"⚠️ No logs were read.\nLet me summarise.\n" + report, "⚠️ No logs were read.\n\n" + report, 17},
		"two notices keep their order":       {"⚠️ one\ntalk\n⚠ two\n" + report, "⚠️ one\n⚠ two\n\n" + report, 4},
		"a fenced block goes":                {"```\nkubectl get pods\n⚠️ in the fence\n```\n" + report, report, 41},
		"a heading first, no severity":       {"talk\n*TL;DR*\nx\n*Root Cause*\ny\n", "*TL;DR*\nx\n*Root Cause*\ny\n", 5},
		"CRLF":                               {"talk\r\n" + strings.ReplaceAll(report, "\n", "\r\n"), strings.ReplaceAll(report, "\n", "\r\n"), 6},
		"prose only mentions root cause":     {"The root cause is memory.\nSeverity: high is my guess.\n", "The root cause is memory.\nSeverity: high is my guess.\n", 0},
		"no Root Cause heading":              {"talk\n🔴 *Severity:* High\n*TL;DR*\nx\n", "talk\n🔴 *Severity:* High\n*TL;DR*\nx\n", 0},
		"Root Cause before any other mark":   {"talk\n*Root Cause*\nx\n🔴 *Severity:* High\n", "talk\n*Root Cause*\nx\n🔴 *Severity:* High\n", 0},
		"talk that says severity":            {"My severity: high guess.\n" + report, "My severity: high guess.\n" + report, 0}, // a label with a level starts the report: doubt cuts nothing
		"a bracketed word is no heading":     {"talk\n*[the evidence so far]*\n" + report, report, 29},
		"a bracket-title root cause is talk": {"talk\n*[the root cause here]*\n🔴 *Severity:* High\n*TL;DR*\nx\n", "talk\n*[the root cause here]*\n🔴 *Severity:* High\n*TL;DR*\nx\n", 0},
	} {
		got, cut := StripPreface(c.in)
		if got != c.out || cut != c.cut {
			t.Errorf("%s: got %q (%d), want %q (%d)", name, got, cut, c.out, c.cut)
		}
	}
}

func TestStripPrefaceIsFastOnALongPreface(t *testing.T) {
	in := strings.Repeat("some talk before the report, line after line\n", 4500) + report
	start := time.Now()
	got, cut := StripPreface(in)
	if got != report || cut != len(in)-len(report) {
		t.Fatalf("cut %d of %d", cut, len(in)-len(report))
	}
	// Linear takes well under a second even under the race detector; a pass per line would take minutes.
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("%v", d)
	}
}

// The report's own severity or confidence line is never cut, whatever dresses it.
func TestStripPrefaceKeepsTheReportsOwnSeverityAndConfidenceLine(t *testing.T) {
	body := "\n*📌 TL;DR*\nPods crash.\n\n*🔍 Root Cause*\nOOM.\n"
	for name, line := range map[string]string{
		"placeholder in the label": "*[emoji placeholder] Severity:* `Low`",
		"a space after the star":   "* Severity:* 🟡 Medium",
		"marks and a level":        "🔴 Critical",
		"a word before":            "*Incident Severity:* High",
		"assessed":                 "Assessed severity: High",
		"numbered":                 "1. *Severity:* High",
		"confidence first":         "*📈 Confidence:* `Low`",
	} {
		in := "Let me write it.\n" + line + body
		got, cut := StripPreface(in)
		if got != line+body || cut != 17 {
			t.Errorf("%s: %q (%d)", name, got, cut)
		}
	}
	// an unclosed fence in the talk, an odd fence in the report: the severity line would go, so nothing is cut
	in := "talk\n```\n🔴 *Severity:* High\n*TL;DR*\nx\n```\n*🔍 Root Cause*\nOOM.\n"
	if got, cut := StripPreface(in); got != in || cut != 0 {
		t.Errorf("fence: %q (%d)", got, cut)
	}
	// prose with the words is not a label
	for _, talk := range []string{"The severity is unclear.", "I am confident that it is memory."} {
		in := talk + "\n" + report
		if got, _ := StripPreface(in); got != report {
			t.Errorf("%q: %q", talk, got)
		}
	}
}

// A fence the talk opens and never closes flips inside and outside for the report: what goes then may hold a line
// that starts a report (a TL;DR or evidence section) while severity, confidence and root cause read the same.
func TestStripPrefaceCutsNothingThatHoldsAReportLine(t *testing.T) {
	in := "talk\n```\n🔴 *Severity:* High\n*TL;DR*\nx\n*Evidence*\n```\nlogs\n```\n*🔍 Root Cause*\nOOM.\n"
	if got, cut := StripPreface(in); got != in || cut != 0 {
		t.Errorf("%q (%d)", got, cut)
	}
	in = "talk\n```\n*TL;DR*\nx\n*Evidence*\n```\n🔴 *Severity:* High\n*🔍 Root Cause*\nOOM.\n"
	if got, cut := StripPreface(in); got != in || cut != 0 {
		t.Errorf("a heading in a fence of the talk: %q (%d)", got, cut)
	}
}
