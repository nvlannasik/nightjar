// Package jsstr measures and cuts strings the way JavaScript does: by UTF-16 code unit. A budget or
// compaction decision made on a different length is a decision TS would not have made, which is a
// replay divergence, so every character cap in the agent goes through here.
package jsstr

import "unicode/utf8"

// units is the UTF-16 width of r: 2 for anything outside the BMP. An invalid byte decodes to
// U+FFFD, one unit.
func units(r rune) int {
	if r >= 0x10000 {
		return 2
	}
	return 1
}

// Len16 is JS `s.length`.
func Len16(s string) int {
	n := 0
	for _, r := range s {
		n += units(r)
	}
	return n
}

// Cut16 is JS `s.slice(0, n)`, except that it never splits a rune: where JS would cut between the
// two halves of a surrogate pair, Cut16 cuts before the pair. That is the recorded divergence.
func Cut16(s string, n int) string {
	used := 0
	for i, r := range s {
		used += units(r)
		if used > n {
			return s[:i]
		}
	}
	return s
}

// Tail16 is JS `s.slice(-n)`, with the same rule: a pair JS would split is dropped whole, so the
// result may be one unit shorter than n. Unlike JS, whose `slice(-0)` is the whole string, Tail16(s, 0)
// is "".
func Tail16(s string, n int) string {
	used := 0
	for i := len(s); i > 0; {
		r, w := utf8.DecodeLastRuneInString(s[:i])
		used += units(r)
		if used > n {
			return s[i:]
		}
		i -= w
	}
	return s
}
