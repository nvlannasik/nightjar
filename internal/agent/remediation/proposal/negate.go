package proposal

import (
	"strings"
	"unicode/utf8"
)

// NEGATED in TS is one regexp with a negative lookahead in a lazy bounded loop, repeated with `+`. Go has
// no lookahead, so it is matched by hand with the same semantics:
//
//	\b(NEGATOR)\b ( [^.;\n]{0,30}? \b(KEYWORD)\b )+      with no CONTRAST word starting inside a gap
//
// "No alerts are firing and nothing is pending" has to lose `firing` too, hence the loop; the gap stops
// at a contrastive conjunction so "no logs, but it is in CrashLoopBackOff" keeps its evidence. Both
// languages: the negators are Indonesian, the words they negate stay English (they are Kubernetes reason
// strings quoted from tool output).

var negators = setOf("no", "zero", "0", "none", "nothing", "neither", "not", "never", "without", "tidak", "tak", "tanpa", "bukan", "belum", "nihil", "nol")

var contrast = setOf("but", "however", "though", "although", "except", "while", "tapi", "tetapi", "namun", "meski", "meskipun", "walau", "walaupun", "kecuali", "sedangkan")

var negatedWords = setOf("alert", "alerts", "firing", "restart", "restarts", "error", "errors", "failure", "failures", "issue", "issues",
	"problem", "problems", "unhealthy", "pending", "failed", "failing", "unavailable", "degraded", "down", "gagal", "galat", "masalah", "kendala")

// gapMax is the `{0,30}?` window, counted in UTF-16 units as JS counts it.
const gapMax = 30

func setOf(w ...string) map[string]bool {
	m := make(map[string]bool, len(w))
	for _, s := range w {
		m[s] = true
	}
	return m
}

func isWord(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// wordAt is the whole \w-run starting at i, lowered in ASCII, when i is a \b start; "" otherwise.
func wordAt(s string, i int) string {
	if i >= len(s) || !isWord(s[i]) || i > 0 && isWord(s[i-1]) {
		return ""
	}
	j := i
	for j < len(s) && isWord(s[j]) {
		j++
	}
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return r
	}, s[i:j])
}

func isKeyword(w string) bool {
	return negatedWords[w] || strings.HasPrefix(w, "crash") || strings.HasPrefix(w, "oom")
}

// keywordEnd is the end of a negatable keyword starting at q, or -1.
func keywordEnd(s string, q int) int {
	if w := wordAt(s, q); w != "" && isKeyword(w) {
		return q + len(w)
	}
	return -1
}

// oneClause is one pass of the `+` group from `from`: the smallest gap (lazy) that is followed by a keyword.
func oneClause(s string, from int) int {
	units := 0
	for q := from; ; {
		if e := keywordEnd(s, q); e >= 0 {
			return e
		}
		if q >= len(s) {
			return -1
		}
		r, w := utf8.DecodeRuneInString(s[q:])
		u := 1
		if r >= 0x10000 {
			u = 2
		}
		if r == '.' || r == ';' || r == '\n' || contrast[wordAt(s, q)] || units+u > gapMax {
			return -1
		}
		units += u
		q += w
	}
}

// negationEnd is the end of the match of a negator ending at e, or -1 when no clause follows it.
func negationEnd(s string, e int) int {
	end := -1
	for {
		next := oneClause(s, e)
		if next < 0 {
			return end
		}
		end, e = next, next
	}
}

// stripNegated is reply.replace(NEGATED, " "): a negation and everything it covers become one space.
func stripNegated(s string) string {
	var b strings.Builder
	copied := 0
	for i := 0; i < len(s); {
		w := wordAt(s, i)
		if w == "" {
			i++
			continue
		}
		if negators[w] {
			if end := negationEnd(s, i+len(w)); end >= 0 {
				b.WriteString(s[copied:i])
				b.WriteByte(' ')
				copied, i = end, end
				continue
			}
		}
		i += len(w)
	}
	b.WriteString(s[copied:])
	return b.String()
}
