// Package feedback is on-call feedback learning: the pure helpers of the `@agent learn` flow, the
// extraction call that turns a thread into human-confirmed knowledge, and the one-click RCA
// buttons. Only humans write incident_feedback; an agent verdict never goes there.
package feedback

import (
	"regexp"
	"sort"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// KeyTerm is a name or error term in a confirmed root cause. Pattern is the term as a
// case-insensitive regex source that matches it literally (the `answer.must` form).
type KeyTerm struct{ Term, Pattern string }

const maxTerms = 6

type rule struct {
	re    *regexp.Regexp
	group int
	keep  func(string) bool
}

var (
	hasDashOrDigit = regexp.MustCompile(`[-\d]`)
	onlyDateChars  = regexp.MustCompile(`^[\d\-./:]+$`)
	rules          = []rule{
		// Whatever the human chose to backtick is a name by their own say-so.
		{re: regexp.MustCompile("`([^`\n]{2,80})`"), group: 1},
		// k8s-shaped names: a dash or a digit keeps "tag/registry/secret" out; a bare date is no name.
		{re: regexp.MustCompile(`\b[a-z0-9]+(?:[-./][a-z0-9]+)+\b`), keep: func(t string) bool { return hasDashOrDigit.MatchString(t) && !onlyDateChars.MatchString(t) }},
		{re: regexp.MustCompile(`\b[A-Z][A-Z0-9]*_[A-Z0-9_]+\b`)},
		{re: regexp.MustCompile(`\b[A-Z][a-z]+(?:[A-Z][a-z0-9]*)+\b`)},
		{re: regexp.MustCompile(`\b[A-Z]{2,}[a-z]+[A-Za-z]*\b`), keep: func(t string) bool { return jsstr.Len16(t) >= 6 }},
		{re: regexp.MustCompile(`\b\d+(?:Ki|Mi|Gi|Ti)\b`)},
	}
)

const regexSpecials = `.*+?^${}()|[]\`

func escape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(regexSpecials, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// KeyTerms are the workload, env var, error state and quantity names a replayed answer must contain
// to agree with the human. Lexical rules: a cause stated only in prose yields none.
func KeyTerms(text string) []KeyTerm {
	type hit struct {
		at   int
		term string
	}
	var found []hit
	for _, r := range rules {
		for _, m := range r.re.FindAllStringSubmatchIndex(text, -1) {
			whole := text[m[0]:m[1]]
			s, off := whole, 0
			if r.group > 0 {
				s = text[m[2*r.group]:m[2*r.group+1]]
			}
			term := jsstr.Trim(s)
			if term == "" || (r.keep != nil && !r.keep(term)) {
				continue
			}
			if r.group > 0 {
				off = strings.Index(whole, term)
			}
			found = append(found, hit{m[0] + off, term})
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].at < found[j].at })
	seen := map[string]bool{}
	out := []KeyTerm{}
	for _, h := range found {
		if seen[h.term] || len(out) == maxTerms {
			continue
		}
		seen[h.term] = true
		out = append(out, KeyTerm{h.term, escape(h.term)})
	}
	return out
}
