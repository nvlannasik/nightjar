package guards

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
