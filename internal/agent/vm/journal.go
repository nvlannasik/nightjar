package vm

import (
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// The journal read (TS agent/vm/journal): the last lines of one systemd unit on a host, redacted on
// the host — and again here, because an agent built from another commit may not, and the text goes
// to an LLM next.

var (
	unitRe   = regexp.MustCompile(`^[A-Za-z0-9@._:-]{1,120}$`)
	unitSufx = regexp.MustCompile(`\.(service|socket|timer|mount|scope|target|path)$`)
)

// UnitName is a systemd unit name; a bare name gets ".service". False for anything else (no paths,
// no options).
func UnitName(raw string) (string, bool) {
	u := jsstr.Trim(raw)
	if !unitRe.MatchString(u) || strings.HasPrefix(u, "-") {
		return "", false
	}
	if unitSufx.MatchString(u) {
		return u, true
	}
	return u + ".service", true
}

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
	{regexp.MustCompile(`(://[^:/` + jsstr.SpaceClass + `@]+:)[^@/` + jsstr.SpaceClass + `]+@`), "${1}[REDACTED]@"},
}

// RedactSecrets is the same redaction devops-vm-agent applies on the host.
func RedactSecrets(text string) string {
	for _, r := range redactions {
		text = r.re.ReplaceAllString(text, r.to)
	}
	return text
}
