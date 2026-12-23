package redact

import (
	"strings"
	"testing"
)

func TestURLStripsCredentialsAndQuery(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:pass@gw.internal:8443/v1": "https://gw.internal:8443/v1",
		"https://TOKEN@gw.internal/v1":          "https://gw.internal/v1", // a token as the user name
		"http://host/mcp?token=abc":             "http://host/mcp",
		"https://api.openai.com/v1":             "https://api.openai.com/v1",
		"https://h.example/p#frag":              "https://h.example/p",
		"http://h.example?":                     "http://h.example/", // WHATWG's toString: an empty path is "/"
	} {
		if got := URL(in); got != want {
			t.Errorf("URL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestURLMissingAndMalformed(t *testing.T) {
	for in, want := range map[string]string{"": "not configured", "  ": "not configured", "://nonsense": "(unparseable)", "gw.internal": "(unparseable)"} {
		if got := URL(in); got != want {
			t.Errorf("URL(%q) = %q, want %q", in, got, want)
		}
	}
}

// Without // after the scheme, everything after the first colon (the password too) is an opaque path
// that clearing the userinfo cannot touch; a URL with no host is no endpoint, so it fails loud.
func TestURLFailsSafeOnASchemelessCredential(t *testing.T) {
	got := URL("user:FAKE-TOKEN-abc123@gw.internal:8443/v1")
	if got != "(unparseable)" || strings.Contains(got, "FAKE-TOKEN") {
		t.Fatalf("got %q", got)
	}
}

// "user:123" reads as host:port, so the password lands in the host and the "@" in the path: a path with an
// "@" in it is a credential in the wrong place, never an endpoint.
func TestURLRefusesAnAtSignInThePath(t *testing.T) {
	for _, in := range []string{"https://user:123/SECRET@h/v1", "https://h/a@b"} {
		if got := URL(in); got != "(unparseable)" {
			t.Errorf("URL(%q) = %q", in, got)
		}
	}
}

func TestURLsRedactsEveryURLInAText(t *testing.T) {
	for in, want := range map[string]string{
		`Post "http://127.0.0.1:41099/mcp?token=QUERYSECRET": EOF`: `Post "http://127.0.0.1:41099/mcp": EOF`,
		`Post "http://TOKENUSER@127.0.0.1:41099/mcp": EOF`:         `Post "http://127.0.0.1:41099/mcp": EOF`,
		`a https://u:p@a.test/x?k=1 then http://b.test/y#f done`:   `a https://a.test/x then http://b.test/y done`,
		`no url here: connection refused`:                          `no url here: connection refused`,
	} {
		if got := URLs(in); got != want {
			t.Errorf("URLs(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestURLsMatchesTheSchemeInAnyCase(t *testing.T) {
	if got := URLs(`Post "HTTP://h.example/mcp?token=abc": EOF`); strings.Contains(got, "abc") {
		t.Errorf("%q", got)
	}
}
