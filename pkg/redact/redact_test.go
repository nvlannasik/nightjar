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

// What counts as a secret by its name: it matches the END of a name (SecretName's own comment says why), so a name
// that merely contains a word (MAX_TOKENS, TOKEN_TTL) stays readable: the timeline is evidence for a root cause.
func TestSecretNameTable(t *testing.T) {
	hidden := []string{"DB_PASSWORD", "clientSecret", "API_TOKEN", "REDIS_PASS", "PGPASS", "ADMIN_PWD", "SIGNING_KEY", "ENCRYPTION_KEY",
		"PRIVATE_KEY", "API_KEY", "ACCESS_KEY", "SECRET_KEY", "MASTER_KEY", "LICENSE_KEY", "SENTRY_DSN", "SLACK_WEBHOOK_URL",
		"basic-auth", "--requirepass", "requirepass", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "STRIPE_SECRET", "DB_CREDENTIALS"}
	readable := []string{"MAX_TOKENS", "AUTH_TOKENS", "TOKEN_TTL", "SESSION_TTL_SECONDS", "REQUEST_TIMEOUT_SECONDS", "TOKEN_EXPIRY_MINUTES",
		"CLUSTER_NAME", "PASSWORD_FILE", "TLS_KEY_PATH", "DB_URL", "FEATURE_ENABLED", "PASSWORD_LENGTH", "enable-token-auth", "PORT",
		"PRIMARY_KEY", "SECRET_NAME", "TOKEN_FILE"}
	for _, n := range hidden {
		if !SecretName(n) {
			t.Errorf("%s must be hidden", n)
		}
	}
	for _, n := range readable {
		if SecretName(n) {
			t.Errorf("%s must stay readable", n)
		}
	}
}

func TestEnvValues(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"DB_PASSWORD", "hunter2", Hidden},
		{"DB_PASSWORD", "$(OTHER_VAR)", "$(OTHER_VAR)"}, // a reference is a name, not a value
		{"CACHE_URL", "redis://:fakepw@host:6379", "redis://:[REDACTED]@host:6379"},
		{"CACHE_URL", "redis://host:6379", "redis://host:6379"},
		{"MAX_TOKENS", "4096", "4096"},
	} {
		if got := Env(c.name, c.in); got != c.want {
			t.Errorf("Env(%s, %q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestArgsFlags(t *testing.T) {
	for in, want := range map[string]string{
		`["--enable-token-auth","--port=80"]`: `["--enable-token-auth","--port=80"]`,
		`["--requirepass","fakepw"]`:          `["--requirepass","(hidden)"]`,
		`["--requirepass=fakepw"]`:            `["--requirepass=(hidden)"]`,
		`["--password","--port=80"]`:          `["--password","--port=80"]`, // the next argument is a flag, not a value
		`["--api-key","fakekey","--port=80"]`: `["--api-key","(hidden)","--port=80"]`,
	} {
		if got := Args(in); got != want {
			t.Errorf("Args(%s)\n got %s\nwant %s", in, got, want)
		}
	}
}
