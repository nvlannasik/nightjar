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
		"talk before the severity line":    {"I will look at it now.\n" + report, report, 23},
		"harness echo":                     {"[SOURCE: tool]\n[OUTPUT START]\n[emoji placeholder removed]\n\n" + report, report, 59},
		"a report that starts at once":     {report, report, 0},
		"blank lines only before":          {"\n\n" + report, "\n\n" + report, 0},
		"a notice before talk":             {"⚠️ No logs were read.\nLet me summarise.\n" + report, "⚠️ No logs were read.\n" + report, 18},
		"two notices keep their order":     {"⚠️ one\ntalk\n⚠ two\n" + report, "⚠️ one\n⚠ two\n" + report, 5},
		"a fenced block goes":              {"```\n*TL;DR*\n⚠️ in the fence\n```\n" + report, report, 32},
		"a heading first, no severity":     {"talk\n*TL;DR*\nx\n*Root Cause*\ny\n", "*TL;DR*\nx\n*Root Cause*\ny\n", 5},
		"CRLF":                             {"talk\r\n" + strings.ReplaceAll(report, "\n", "\r\n"), strings.ReplaceAll(report, "\n", "\r\n"), 6},
		"prose only mentions root cause":   {"The root cause is memory.\nSeverity: high is my guess.\n", "The root cause is memory.\nSeverity: high is my guess.\n", 0},
		"no Root Cause heading":            {"talk\n🔴 *Severity:* High\n*TL;DR*\nx\n", "talk\n🔴 *Severity:* High\n*TL;DR*\nx\n", 0},
		"Root Cause before any other mark": {"talk\n*Root Cause*\nx\n🔴 *Severity:* High\n", "talk\n*Root Cause*\nx\n🔴 *Severity:* High\n", 0},
		"talk that says severity":          {"My severity: high guess.\n" + report, report, 25},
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
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Errorf("%v", d)
	}
}
