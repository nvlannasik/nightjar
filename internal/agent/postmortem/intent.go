package postmortem

import (
	"regexp"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Intent values.
const (
	IntentPostmortem = "postmortem"
	IntentDeclined   = "declined"
)

// `@agent postmortem` in an incident thread. The trigger is ANCHORED to the START of the mention:
// "is the root cause in the postmortem right?" and "we'll do the postmortem later" mention the word
// in passing and must fall through to the normal investigation path. The grammar: optional polite
// lead-ins, optional verb, optional article, then the ask word itself. JS semantics: `\s` is the JS
// set, `/i` folds ASCII only, and the `(?!…)` lookahead after "write up" is a hand-written check.

const (
	sp      = "[" + jsstr.SpaceClass + "]"
	leadin  = `(?:(?:please|tolong|can you|could you|pls|bisa|minta|mohon)` + sp + `+)+`
	verb    = `(?:(?:di)?(?:bikin|buat)(?:kan|in)?|make|write|draft|generate|create|do)` + sp + `+`
	article = `(?:a|an|the)` + sp + `+`
	// ask is a capture group: the caller inspects what matched for the "write up" lookahead.
	ask = `(postmortem|post-mortem|incident review|write-up|write up)`
)

func ci(p string) *regexp.Regexp { return regexp.MustCompile(jsstr.CaseFoldASCII(p)) }

var (
	askAnchor      = ci(`^` + sp + `*(?:` + leadin + `)?(?:` + verb + `)?(?:` + article + `)?` + ask)
	janganAnchor   = ci(`^` + sp + `*jangan` + sp + `+(?:` + verb + `)?(?:` + article + `)?` + ask)
	skipAnchor     = ci(`^` + sp + `*skip` + sp + `+(?:` + article + `)?` + ask)
	noPostmortem   = ci(`^` + sp + `*no` + sp + `+post[- ]?mortem\b`)
	declineRest    = ci(`\b(nanti|later|skip|not now|ga usah|gak usah|nggak usah)\b`)
	whWord         = ci(`^` + sp + `+(?:why|what|when|where|who|how)\b`)
	negatedDecline = ci(`\b(jangan` + sp + `+lupa|don['’]?t` + sp + `+forget|don['’]?t` + sp + `+skip)\b`)
)

// askAt is whether re matches at the start, with "write up" counting only when it is NOT followed by
// a WH-word: "write up why the checkout pod restarts" asks for an explanation, not a document.
func askAt(re *regexp.Regexp, s string) bool {
	m := re.FindStringSubmatchIndex(s)
	if m == nil {
		return false
	}
	a, b := m[len(m)-2], m[len(m)-1]
	return !(jsstr.LowerASCII(s[a:b]) == "write up" && whWord.MatchString(s[b:]))
}

// Intent reads a mention as "postmortem", "declined" (a deferral or refusal: "postmortem nanti aja"
// is not a request, the incident-208 lesson) or "" (not about a postmortem).
func Intent(text string) string {
	stripped := jsstr.Trim(negatedDecline.ReplaceAllString(text, ""))
	if askAt(janganAnchor, stripped) || askAt(skipAnchor, stripped) || noPostmortem.MatchString(stripped) {
		return IntentDeclined
	}
	if !askAt(askAnchor, stripped) {
		return ""
	}
	if declineRest.MatchString(stripped) {
		return IntentDeclined
	}
	return IntentPostmortem
}
