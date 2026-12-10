package jsstr

import "testing"

func TestAsciiHelpers(t *testing.T) {
	if got := LowerASCII("AbCK"); got != "abcK" {
		t.Errorf("LowerASCII %q", got)
	}
	if got := CaseFoldASCII(`\bab[Cd]`); got != `\b[aA][bB][Cd]` {
		t.Errorf("CaseFoldASCII %q", got)
	}
	if got := Truncate("abcdef", 4); got != "abcd...[truncated 2 chars]" {
		t.Errorf("Truncate %q", got)
	}
	if got := Truncate("abc", 4); got != "abc" {
		t.Errorf("Truncate short %q", got)
	}
}
