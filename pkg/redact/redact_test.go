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

// A JSON key (the MCP server's) is a secret by the END of its name: a name that merely mentions a word describes or
// points at a secret and holds none.
func TestSecretNameIsTheEndOfAKey(t *testing.T) {
	for n, want := range map[string]bool{"DB_PASSWORD": true, "clientSecret": true, "PGPASS": true, "SIGNING_KEY": true, "SENTRY_DSN": true,
		"SLACK_WEBHOOK_URL": true, "basic-auth": true, "--requirepass": true, "secretKeyRef": false, "imagePullSecrets": false,
		"tokenTTL": false, "PRIMARY_KEY": false, "MAX_TOKENS": false, "secretName": false} {
		if SecretName(n) != want {
			t.Errorf("SecretName(%s) = %v", n, !want)
		}
	}
}

// An environment variable or a flag is hidden by its name AND its value: a name that ends in a secret word always
// (but for a $(VAR) reference); one that mentions a secret word anywhere, or ends in _KEY, unless it points at
// something (_FILE, _URL...) or its value is a plain number, boolean or duration.
func TestSecretValueTable(t *testing.T) {
	for _, c := range []struct {
		name, value string
		hidden      bool
	}{
		{"DB_PASSWORD", "hunter2", true}, {"DB_PASSWORD", "4096", true}, {"DB_PASSWORD", "$(OTHER_VAR)", false},
		{"clientSecret", "x1y2z3", true}, {"API_TOKEN", "abc", true}, {"REDIS_PASS", "abc", true}, {"PGPASS", "abc", true},
		{"ADMIN_PWD", "abc", true}, {"SIGNING_KEY", "abc", true}, {"ENCRYPTION_KEY", "abc", true}, {"PRIVATE_KEY", "abc", true},
		{"API_KEY", "abc", true}, {"ACCESS_KEY", "abc", true}, {"SECRET_KEY", "abc", true}, {"MASTER_KEY", "abc", true},
		{"LICENSE_KEY", "abc", true}, {"SENTRY_DSN", "https://k@h/1", true}, {"SLACK_WEBHOOK_URL", "https://h/x", true},
		{"basic-auth", "u:p", true}, {"requirepass", "abc", true},
		// the live image hid these: a name that mentions a word, not ends in it
		{"API_KEYS", "abc", true}, {"API_KEY_2", "abc", true}, {"DB_PASSWORD_OLD", "abc", true}, {"DB_PASSWORD_1", "abc", true},
		{"JWT_SECRET_V2", "abc", true}, {"OPENAI_API_KEY_BACKUP", "abc", true}, {"TOKEN_PROD", "abc", true},
		{"SECRET_KEY_FALLBACKS", "abc", true}, {"AUTH_TOKENS", "abc,def", true}, {"VAULT_SECRET_ID", "abc", true},
		{"DB_PW", "abc", true}, {"ADMIN_CREDS", "abc", true}, {"STRIPE_KEYS", "abc", true}, {"SLACK_WEBHOOK", "https://h/x", true},
		// a value that says it is no secret
		{"MAX_TOKENS", "4096", false}, {"TOKEN_TTL_SECONDS", "3600", false}, {"PASSWORD_LENGTH", "16", false}, {"TOKEN_BUCKET_SIZE", "100", false},
		{"SECRET_ROTATION", "true", false}, {"TOKEN_TTL", "15m", false}, {"TOKEN_EXPIRY", "1h30m", false},
		// a name that points at something
		{"SECRET_NAME", "db-creds", false}, {"PASSWORD_FILE", "/run/pw", false}, {"TLS_KEY_PATH", "/k", false}, {"TOKEN_DIR", "/t", false},
		{"TOKEN_URL", "https://idp/token", false}, {"TOKEN_URI", "x", false}, {"TOKEN_ENDPOINT", "x", false}, {"DB_PASSWORD_HOST", "h", false},
		{"TOKEN_ISSUER", "x", false}, {"TOKEN_AUDIENCE", "x", false}, {"TOKEN_HEADER", "X-Auth", false}, {"TOKEN_TYPE", "Bearer", false},
		{"TOKEN_ALGORITHM", "RS256", false},
		{"PUBLIC_KEY", "ssh-rsa AAA", false}, {"PRIMARY_KEY", "id", false}, {"PARTITION_KEY", "p", false}, {"SORT_KEY", "s", false},
		{"ROUTING_KEY", "r", false}, {"CACHE_KEY", "c", false},
		{"SSL_KEY", "/etc/ssl/key.pem", false}, {"key", "/etc/tls/tls.key", false}, // an absolute path is a pointer only with two segments or more
		{"DB_PASSWORD_OLD", "/hunter2", true}, {"DB_PASSWORD_OLD", "/etc/app/config.yaml", false}, {"DB_PASSWORD_OLD", "/etc/app/", false}, {"TOKEN_PROD", "/hunter2/", true},
		{"DB_PASSWORD", "/etc/x", true}, {"API_KEY_2", "/abc+def==", true},
		{"enable-token-auth", "true", false}, {"PORT", "80", false}, {"CLUSTER_NAME", "dev", false},
	} {
		if got := SecretValue(c.name, c.value); got != c.hidden {
			t.Errorf("SecretValue(%s, %q) = %v, want %v", c.name, c.value, got, c.hidden)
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
		`["--enable-token-auth=true"]`:        `["--enable-token-auth=true"]`,
		`["--requirepass","fakepw"]`:          `["--requirepass","(hidden)"]`,
		`["--requirepass=fakepw"]`:            `["--requirepass=(hidden)"]`,
		`["--password","--port=80"]`:          `["--password","--port=80"]`, // the next argument is a flag, not a value
		`["--api-key","fakekey","--port=80"]`: `["--api-key","(hidden)","--port=80"]`,
		`["--token-ttl","15m"]`:               `["--token-ttl","15m"]`,
		`["--api-keys=fake1,fake2"]`:          `["--api-keys=(hidden)"]`,
		// the value of a bare flag still goes through Secrets, and a NAME=value after --env/-e/--set is judged by NAME
		`["--db-url","postgres://u:pw@h/db"]`:        `["--db-url","postgres://u:[REDACTED]@h/db"]`,
		`["--conn","password=abc"]`:                  `["--conn","password=[REDACTED]"]`,
		`["--env","DB_PASSWORD=hunter2"]`:            `["--env","DB_PASSWORD=(hidden)"]`,
		`["-e","DB_PASSWORD_OLD=x"]`:                 `["-e","DB_PASSWORD_OLD=(hidden)"]`,
		`["--set","api_key=abc"]`:                    `["--set","api_key=(hidden)"]`,
		`["-e","MAX_TOKENS=4096","--env","PORT=80"]`: `["-e","MAX_TOKENS=4096","--env","PORT=80"]`,
		`["--env","CACHE_URL=redis://:fakepw@h"]`:    `["--env","CACHE_URL=redis://:[REDACTED]@h"]`,
		// a value that belongs to a secret flag is hidden whole, white space or not
		`["--password","my pass word"]`:                               `["--password","(hidden)"]`,
		`["--token","abc def"]`:                                       `["--token","(hidden)"]`,
		`["--password=my secret"]`:                                    `["--password=(hidden)"]`,
		`["--key","/etc/tls/tls.key"]`:                                `["--key","/etc/tls/tls.key"]`,
		`["--ref","$(DB_PASSWORD)"]`:                                  `["--ref","$(DB_PASSWORD)"]`,
		`["sh","-c","redis-server --requirepass fakepw --port 6379"]`: `["sh","-c","redis-server --requirepass (hidden) --port 6379"]`,
		`["sh","-c","app --db-password=fakepw --enable-token-auth --max-tokens 4096"]`: `["sh","-c","app --db-password=(hidden) --enable-token-auth --max-tokens 4096"]`,
	} {
		if got := Args(in); got != want {
			t.Errorf("Args(%s)\n got %s\nwant %s", in, got, want)
		}
	}
}
