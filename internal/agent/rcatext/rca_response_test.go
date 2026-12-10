package rcatext

import "testing"

func TestIsRCAResponse(t *testing.T) {
	rca := "*🔴 Severity:* `critical`\n\n*⚡ TL;DR*\n- orders-api is unreadable upstream\n\n*🎯 Root Cause*\norders-api returns 502"
	dump := "Here are the last 10 log lines from the affected pod, as requested:\n\n```\n{\"level\":\"info\"}\n```"
	for text, want := range map[string]bool{
		rca: true, dump: false,
		"*📍 Root Cause*\nx\n*Evidence*\ny":            true, // a second heading stands in for the severity line
		"*📍 Root Cause*\nx":                           false,
		"the root cause is a *bad* deploy":            false,
		"*🟠 Severity:* [Critical|High]\n*Root Cause*": false, // the template placeholder is not a level
	} {
		if got := IsRCAResponse(text); got != want {
			t.Errorf("IsRCAResponse(%q) = %v, want %v", text, got, want)
		}
	}
}

// TS blocks.test.ts: the severity line as the model actually writes it, one verbatim shape per live run.
func TestSeverityShapes(t *testing.T) {
	const rc = "\n\n*📍 Root Cause*\ncheckout-gateway is failing its readiness probe."
	for line, want := range map[string]string{
		"*🔴 Severity:* `Critical`": "critical", "🟠 Severity: High": "high",
		"🔴 Severity: *Critical*": "critical", "*🟡 Severity: Medium*": "medium",
		"Severity 🔴🔴🔴🔴: High":                              "high", // 9 UTF-16 units between the word and the colon: inside the window of 10
		"Severity 🔴🔴🔴🔴🔴🔴: High":                            "",     // 13: outside it. rune counting would accept this one
		"*🔴 Severity:* `P1`":                               "",
		"The severity is high":                             "", // no colon: prose
		"*[emoji] Severity:* `[Critical|High|Medium|Low]`": "",
	} {
		if got := ParseSeverity(line + rc); got != want {
			t.Errorf("ParseSeverity(%q) = %q, want %q", line, got, want)
		}
		if got := IsRCAResponse(line + rc); got != (want != "") {
			t.Errorf("IsRCAResponse(%q) = %v", line, got)
		}
	}
	if IsRCAResponse("*🔴 Severity:* `Critical`\n\nStill looking into it.") {
		t.Error("a severity line alone is not an RCA: Root Cause is required")
	}
}

func TestExtractSectionHardBreaks(t *testing.T) {
	const hb = "🔴 Severity: *Critical*\n\n*⚡ TL;DR*  \nService is returning HTTP 504s.\n\n*📍 Root Cause*  \n1. probes fail.\n\n*📊 Evidence*  \n• refused.\n"
	for label, want := range map[string]string{"Root Cause": "1. probes fail.", "TL;DR": "Service is returning HTTP 504s.", "Evidence": "• refused.", "Runbook": ""} {
		if got, ok := ExtractSection(hb, label); got != want || ok != (want != "") {
			t.Errorf("ExtractSection(%q) = %q,%v want %q", label, got, ok, want)
		}
	}
}

func TestExtractRootCause(t *testing.T) {
	for in, want := range map[string]string{
		"*📍 Root Cause*\nline one\n  line   two\n\n*📊 Evidence*\ne": "line one line two",
		"Root Cause: bad image tag\nmore\n📊 Evidence\nx":            "bad image tag more",
		"no such heading":  "",
		"*📍 Root Cause*\n": "",
	} {
		if got := ExtractRootCause(in); got != want {
			t.Errorf("ExtractRootCause(%q) = %q, want %q", in, got, want)
		}
	}
}
