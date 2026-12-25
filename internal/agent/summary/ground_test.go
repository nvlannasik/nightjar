package summary

import "testing"

func TestAClockTimeIsOneWord(t *testing.T) {
	h := newHaystack("The alert fired at 07:56 and 07:57.", "A", "shop", "dev", nil)
	if got := h.missing("fired at 07:56"); got != "" {
		t.Errorf("found clock time reported missing: %q", got)
	}
	if got := h.missing("fired at 07:58"); got != "07:58" {
		t.Errorf("missing = %q, want 07:58", got)
	}
	if got := newHaystack("at 7 and 56", "A", "shop", "dev", nil).missing("at 07:56"); got != "07:56" {
		t.Errorf("parts found apart must not ground a clock time, got %q", got)
	}
}

func TestGround(t *testing.T) {
	analysis := "Root Cause: node-b ran out of memory (OOMKilled) after orders-api 1.9.0 shipped; gateway-tls expired, the CrashLoopBackOff followed. HTTP 5xx on /checkout."
	h := newHaystack(analysis, "PodCrashLooping", "shop", "dev", map[string]string{"pod": "orders-api-7d9f", "severity": "critical"})
	tests := []struct {
		text    string
		missing string // "" = grounded
	}{
		{"node-b runs out of memory", ""},
		{"orders-api answers 5xx after 1.9.0", ""},
		{"TLS certificate of gateway-tls expired", ""},
		{"OOM kills on CPU pressure", ""},               // OOM and CPU are not identifiers
		{"shop doesn't answer", ""},                     // an apostrophe alone is not one
		{"orders-api's pods restart", ""},               // a possessive is not part of the name
		{"CrashLoopBackOff after a deploy", ""},         // a capital inside, found without case
		{"pods crash looping in shop", ""},              // plain words
		{"PodCrashLooping in shop", ""},                 // the alert's name
		{"orders-api-7d9f restarts", ""},                // a label value
		{"checkout fails on /checkout", ""},             // a slash
		{"the node ran out of memory.", ""},             // a full stop at the end is not a dot inside
		{"node-c runs out of memory", "node-c"},         // invented
		{"orders-api answers 5xx after 2.0.1", "2.0.1"}, // an invented version
		{"payments-db is down", "payments-db"},          // invented
		{"settlementWorker lags", "settlementWorker"},   // a capital after a small letter
		{"ingress-nginx restarts 14 times", "ingress-nginx"},
		{"restarts 14 times", "14"}, // a number that is nowhere
		{"out of memory on node-b", ""},
		{"checkout answers 4xx", ""}, // a class of answers, found nowhere above
		{"OOM-killed", ""},           // a dash, found as OOMKilled once the dash is gone
		{"out-of-memory kills", ""},  // R5: every part of three letters or more is found, "of" is not looked for
		{"memory-killed pods", ""},   // both parts occur, apart
		{"node-b-c", "node-b-c"},     // one part of three letters is not a compound: the whole word is looked for
		{"disk-pressure on node-b", "disk-pressure"},
		{"started at 07:56", "07:56"},
	}
	for _, tc := range tests {
		if got := h.missing(tc.text); got != tc.missing {
			t.Errorf("%q: missing %q, want %q", tc.text, got, tc.missing)
		}
	}
}
