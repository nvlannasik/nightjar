package skills

import (
	"fmt"
	"regexp"
	"strings"
)

// A skill's `when` is a JS regex (flags gi). Go's RE2 expresses everything the shipped skills use
// except one construct: a negative lookahead at the end of an alternative, e.g.
// `\bidle\b(?! in\b)`. translateWhen strips that one form into a guard checked after the match;
// every other JS-only construct (lookbehind, backreference, lookahead elsewhere) is an error that
// fails boot naming the file.
//
// shortcut: one guarded alternative per pattern, and a rejected match is not retried through the
// pattern's other alternatives at the same position — JS would backtrack into them. Upgrade when a
// second guarded skill ships.
type when struct {
	re    *regexp.Regexp
	guard *guard
}

type guard struct {
	alt  *regexp.Regexp // the guarded alternative, anchored: does this match text come from it?
	look *regexp.Regexp // the lookahead body, anchored at the end of the match
}

func translateWhen(src string) (*when, error) {
	alts, err := splitAlternatives(src)
	if err != nil {
		return nil, err
	}
	var g *guard
	plain := make([]string, len(alts))
	for i, alt := range alts {
		body, look, ok := trailingNegLookahead(alt)
		if !ok {
			if strings.Contains(alt, "(?!") || strings.Contains(alt, "(?=") {
				return nil, fmt.Errorf("lookahead is supported only at the end of an alternative: %s", alt)
			}
			plain[i] = alt
			continue
		}
		if g != nil {
			return nil, fmt.Errorf("more than one lookahead alternative in one pattern")
		}
		plain[i] = body
		if g, err = newGuard(body, look); err != nil {
			return nil, err
		}
	}
	re, err := regexp.Compile("(?i)" + strings.Join(plain, "|"))
	if err != nil {
		return nil, err
	}
	return &when{re: re, guard: g}, nil
}

func newGuard(body, look string) (*guard, error) {
	alt, err := regexp.Compile(`(?i)^(?:` + body + `)$`)
	if err != nil {
		return nil, err
	}
	la, err := regexp.Compile(`(?i)^(?:` + look + `)`)
	if err != nil {
		return nil, err
	}
	return &guard{alt: alt, look: la}, nil
}

// find is matchAll: every non-overlapping match, minus those the guard rejects.
func (w *when) find(text string) []string {
	var out []string
	for _, loc := range w.re.FindAllStringIndex(text, -1) {
		m := text[loc[0]:loc[1]]
		if w.guard != nil && w.guard.alt.MatchString(m) && w.guard.look.MatchString(text[loc[1]:]) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// splitAlternatives splits at top-level `|`, ignoring escapes, character classes and groups.
func splitAlternatives(src string) ([]string, error) {
	var alts []string
	depth, start, inClass := 0, 0, false
	for i := 0; i < len(src); i++ {
		switch c := src[i]; {
		case c == '\\':
			i++
		case inClass:
			inClass = c != ']'
		case c == '[':
			inClass = true
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("unbalanced )")
			}
		case c == '|' && depth == 0:
			alts = append(alts, src[start:i])
			start = i + 1
		}
	}
	if depth != 0 || inClass {
		return nil, fmt.Errorf("unterminated group or class")
	}
	return append(alts, src[start:]), nil
}

// trailingNegLookahead splits `X(?!Y)` into X and Y when the alternative ends with exactly that.
func trailingNegLookahead(alt string) (body, look string, ok bool) {
	if !strings.HasSuffix(alt, ")") {
		return "", "", false
	}
	depth, inClass := 0, false
	for i := len(alt) - 1; i >= 0; i-- {
		if i > 0 && alt[i-1] == '\\' && backslashRun(alt, i-1)%2 == 1 {
			continue // an escaped char, not structure
		}
		switch c := alt[i]; {
		case inClass:
			inClass = c != '['
		case c == ']':
			inClass = true
		case c == ')':
			depth++
		case c == '(':
			depth--
			if depth == 0 {
				if strings.HasPrefix(alt[i:], "(?!") {
					return alt[:i], alt[i+3 : len(alt)-1], true
				}
				return "", "", false
			}
		}
	}
	return "", "", false
}

// backslashRun counts the consecutive backslashes ending at index i.
func backslashRun(s string, i int) int {
	n := 0
	for ; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n
}
