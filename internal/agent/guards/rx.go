// Package guards holds the agent's deterministic text guards: checks on what the model says and on
// what tools return, never a second model call. Each is a port of the TS guard of the same name, and
// the patterns keep JS semantics where Go's differ: `\s` is the JS set, `/i` folds ASCII only, `\b`
// is ASCII, and the JS lookarounds are hand-written checks.
package guards

import (
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// sp is a JS `\s` as a stand-alone class.
const sp = "[" + jsstr.SpaceClass + "]"

var wsRun = regexp.MustCompile(sp + "+")

// splitWS is JS `s.split(/\s+/)`: an empty string is [""], leading and trailing space give "".
func splitWS(s string) []string { return wsRun.Split(s, -1) }

// ci is jsstr.CaseFoldASCII under the name the patterns use.
var ci = jsstr.CaseFoldASCII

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

// unitsIdx is units(s) plus a map from an offset in that string back to an offset in s, for the
// guards that rewrite the original text after matching in unit space. A match never starts or ends
// between the two placeholders of one astral rune (every pattern that uses it is anchored by ASCII
// on both sides).
func unitsIdx(s string) (string, func(int) int) {
	u := units(s)
	if u == s {
		return s, func(i int) int { return i }
	}
	m := make([]int, 0, len(u)+1)
	pos := 0
	for _, r := range s {
		n := len(string(r))
		if r >= 0x10000 {
			m = append(m, pos, pos, pos, pos, pos, pos) // 2 placeholders x 3 bytes
		} else {
			for k := 0; k < n; k++ {
				m = append(m, pos+k)
			}
		}
		pos += n
	}
	m = append(m, pos)
	return u, func(i int) int { return m[i] }
}

// lineStarts are the offsets a JS multiline `^` matches: 0 and after \n, \r, U+2028, U+2029.
func lineStarts(s string) []int {
	out := []int{0}
	for i, r := range s {
		if r == '\n' || r == '\r' || r == 0x2028 || r == 0x2029 {
			out = append(out, i+len(string(r)))
		}
	}
	return out
}

// extractSection is rcatext.ExtractSection with TS truthiness: "" when the section is absent or empty.
func extractSection(text, label string) string {
	body, _ := rcatext.ExtractSection(text, label)
	return body
}
