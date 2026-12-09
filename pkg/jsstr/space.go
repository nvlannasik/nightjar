package jsstr

import (
	"strings"
	"unicode"
)

// SpaceClass is what a JS `\s` matches, spelled for use INSIDE a regexp character class. Go's `\s`
// is ASCII only, so a class built from this is the one place the JS set lives as a pattern.
const SpaceClass = `\x09-\x0d \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`

// IsSpace is the JS `\s` set (and what String.prototype.trim strips): Unicode White_Space plus
// U+FEFF, but not U+0085, which Go's unicode.IsSpace takes and JS does not.
func IsSpace(r rune) bool { return r != 0x85 && (unicode.IsSpace(r) || r == 0xfeff) }

// Trim is JS String.prototype.trim.
func Trim(s string) string { return strings.TrimFunc(s, IsSpace) }
