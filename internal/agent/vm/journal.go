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
