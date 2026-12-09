// Package guards holds the agent's deterministic text guards: checks on what the model says and on
// what tools return, never a second model call. Each is a port of the TS guard of the same name, and
// the patterns keep JS semantics where Go's differ: `\s` is the JS set, `/i` folds ASCII only, `\b`
// is ASCII, and the JS lookarounds are hand-written checks.
package guards

import (
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// sp is a JS `\s` as a stand-alone class.
const sp = "[" + jsstr.SpaceClass + "]"

var wsRun = regexp.MustCompile(sp + "+")

// splitWS is JS `s.split(/\s+/)`: an empty string is [""], leading and trailing space give "".
func splitWS(s string) []string { return wsRun.Split(s, -1) }

// ci makes the letters of a pattern case-insensitive in ASCII only, as JS /i does without the u
// flag: Go's (?i) would also fold U+212A into k and U+017F into s. Escapes (`\b`) and character
// classes are copied as written, so a class that needs both cases spells them.
func ci(pattern string) string {
	var b strings.Builder
	inClass := false
	rs := []rune(pattern)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\\' && i+1 < len(rs):
			b.WriteRune(r)
			i++
			b.WriteRune(rs[i])
		case inClass:
			inClass = r != ']'
			b.WriteRune(r)
		case r == '[':
			inClass = true
			b.WriteRune(r)
		case r >= 'a' && r <= 'z':
			b.WriteString("[" + string(r) + string(r-32) + "]")
		case r >= 'A' && r <= 'Z':
			b.WriteString("[" + string(r+32) + string(r) + "]")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// trimEndJS and trimStartJS are String.prototype.trimEnd / trimStart.
func trimEndJS(s string) string   { return strings.TrimRightFunc(s, jsstr.IsSpace) }
func trimStartJS(s string) string { return strings.TrimLeftFunc(s, jsstr.IsSpace) }

var jsTrim = jsstr.Trim

// units spells every astral rune as two BMP placeholders, so that a regexp window like `[^\n]{0,60}`
// counts UTF-16 units as the JS regexp does. Only for patterns that match ASCII and skip the rest.
func units(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r >= 0x10000 }) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if r >= 0x10000 {
			b.WriteString("")
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
