package topology

import (
	"strings"
	"testing"
)

func TestRedactStripsCredentialsAndQuery(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:pass@gw.internal:8443/v1": "https://gw.internal:8443/v1",
		"http://host/mcp?token=abc":             "http://host/mcp",
		"https://api.openai.com/v1":             "https://api.openai.com/v1",
		"https://h.example/p#frag":              "https://h.example/p",
		"http://h.example?":                     "http://h.example/", // WHATWG's toString: an empty path is "/"
	} {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedactMissingAndMalformed(t *testing.T) {
	for in, want := range map[string]string{"": "not configured", "  ": "not configured", "://nonsense": "(unparseable)", "gw.internal": "(unparseable)"} {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

// Without // after the scheme, everything after the first colon (the password too) is an opaque path
// that clearing the userinfo cannot touch; a URL with no host is no endpoint, so it fails loud.
func TestRedactFailsSafeOnASchemelessCredential(t *testing.T) {
	got := Redact("user:FAKE-TOKEN-abc123@gw.internal:8443/v1")
	if got != "(unparseable)" || strings.Contains(got, "FAKE-TOKEN") {
		t.Fatalf("got %q", got)
	}
}
