package jsstr

import (
	"fmt"
	"strings"
)

// CaseFoldASCII makes the letters of a pattern case-insensitive in ASCII only, as JS /i does without the u
// flag: Go's (?i) would also fold U+212A into k and U+017F into s. Escapes (`\b`) and character
// classes are copied as written, so a class that needs both cases spells them.
func CaseFoldASCII(pattern string) string {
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

// LowerASCII lowers A-Z only, as a JS /i without the u flag folds: strings.ToLower would also turn
// U+212A (Kelvin) into k.
func LowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return r
	}, s)
}

// Truncate is TS utils/truncate: cut to max UTF-16 units and say how many went.
func Truncate(s string, max int) string {
	n := Len16(s)
	if n <= max {
		return s
	}
	return fmt.Sprintf("%s...[truncated %d chars]", Cut16(s, max), n-max)
}
