package redact

import (
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// The text redaction devops-vm-agent applies on the host before a journal leaves it; ours repeats it, because
// an agent built from another commit may not, and the text goes to an LLM next.

const (
	sp      = "[" + jsstr.SpaceClass + "]"
	tokChar = `[A-Za-z0-9._~+/=-]`
	b64     = `[A-Za-z0-9_-]{8,}`
)

func ci(p string) *regexp.Regexp { return regexp.MustCompile(jsstr.CaseFoldASCII(p)) }

type redaction struct {
	re *regexp.Regexp
	to string
}

// redactions are the patterns devops-vm-agent applies before the journal leaves the host, in order.
var redactions = []redaction{
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`), "[REDACTED PRIVATE KEY]"},
	{ci(`\b(bearer)` + sp + `+` + tokChar + `{8,}`), "${1} [REDACTED]"},
	{regexp.MustCompile(`\beyJ` + b64 + `\.` + b64 + `\.` + b64), "[REDACTED JWT]"},
	{ci(`\b([a-zA-Z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|credential)s?)(` + sp + `*[=:]` + sp + `*)` +
		`("[^"]*"|'[^']*'|[^` + jsstr.SpaceClass + `,;&"']+)`), "${1}${2}[REDACTED]"},
	{regexp.MustCompile(`(://[^:/` + jsstr.SpaceClass + `@]*:)[^@/` + jsstr.SpaceClass + `]+@`), "${1}[REDACTED]@"}, // * : redis://:pw@host
}

// Secrets is the same redaction devops-vm-agent applies on the host.
func Secrets(text string) string {
	for _, r := range redactions {
		text = r.re.ReplaceAllString(text, r.to)
	}
	return text
}

// secretName matches the END of a name, like the MCP server's rule: a name that merely mentions a word (MAX_TOKENS,
// TOKEN_TTL, PASSWORD_FILE, SECRET_NAME) describes or points at a secret and holds none, and the timeline is
// evidence for a root cause. A bare _KEY is not enough (PRIMARY_KEY): only a word that makes it a secret before it.
var secretName = regexp.MustCompile(`(?:password|passwd|pwd|pass|secret|token|credentials?|passphrase|dsn|basic[_-]?auth|webhook[_-]?url|` +
	`(?:signing|encryption|private|api|access|secret|master|license|ssh|jwt|hmac)[_-]?key|secret[_-]?key[_-]?base)$`)

// SecretName: a JSON key that says it holds a secret by the END of its name (case-insensitive, "_" and "-" alike).
func SecretName(name string) bool { return secretName.MatchString(strings.ToLower(name)) }

var (
	// mentionsSecret is a name that says "secret" anywhere, or ends in a bare key, keys, pw or creds: SECRET_KEY_FALLBACKS,
	// DB_PASSWORD_OLD, TOKEN_PROD, API_KEYS. An environment variable or a flag takes the value into account.
	mentionsSecret = regexp.MustCompile(`password|passwd|secret|token|api[_-]?key|access[_-]?key|credential|private[_-]?key|passphrase|dsn|webhook|(?:^|[_-])(?:keys?|pw|creds)$`)
	// pointsAtSomething is a name that holds where a secret is, not the secret (a bare _KEY too: PUBLIC_KEY).
	pointsAtSomething = regexp.MustCompile(`[_-](?:name|file|path|dir|url|uri|endpoint|host|issuer|audience|header|type|algorithm)$|(?:public|primary|partition|sort|routing|cache)[_-]?key$`)
	// plainValue is a number, a boolean, a duration or an absolute path of two segments or more (a pointer; "/hunter2" is one segment, a password that starts with a slash): MAX_TOKENS=4096, TOKEN_TTL=15m, SSL_KEY=/etc/ssl/key.pem.
	plainValue = regexp.MustCompile(`^(?:-?\d+(?:\.\d+)?|true|false|(?:\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h))+|(?:/[\w.-]+){2,}/?)$`)
	// reference is a value that only names another variable, $(VAR): nothing to hide.
	reference = regexp.MustCompile(`^\$\([A-Za-z_][A-Za-z0-9_]*\)$`)
)

// SecretValue says whether the value of an environment variable or a flag is to be hidden, by its name AND its value.
// A name that ends in a secret word always is (a $(VAR) reference apart). A name that only mentions one is, unless it
// points at something (_FILE, _URL; a webhook URL still ends in a secret word) or the value is a plain number, boolean
// or duration. _ID is not harmless: VAULT_SECRET_ID.
func SecretValue(name, value string) bool {
	n := strings.ToLower(name)
	switch {
	case reference.MatchString(value):
		return false
	case secretName.MatchString(n):
		return true
	case pointsAtSomething.MatchString(n) || plainValue.MatchString(strings.ToLower(value)):
		return false
	}
	return mentionsSecret.MatchString(n)
}
