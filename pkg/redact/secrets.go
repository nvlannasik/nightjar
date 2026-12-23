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

// SecretName: a variable, flag or key name that says it holds a secret (case-insensitive, "_" and "-" alike).
func SecretName(name string) bool { return secretName.MatchString(strings.ToLower(name)) }
