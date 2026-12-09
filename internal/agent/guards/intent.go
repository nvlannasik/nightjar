package guards

import "regexp"

// Keyword regexes, not a classifier: misses exotic phrasing, and the failure is graceful (the capped
// answer ends with an offer to investigate).
var (
	investigateRE = regexp.MustCompile(ci(jsRE(`\b(investigat\w*|investigasi|selidiki|usut|diagnos\w*|root\s?cause|rca|kenapa|why\b)`)))
	// `(di|men|ter)?` because Indonesian prefixes the verb: "dijelasin" missed `\bjelas` live.
	tourVerbRE    = regexp.MustCompile(ci(jsRE(`\b((di|men|ter)?jelas\w*|explain\w*|describe|overview|gambaran|onboard\w*|walk ?me ?through|guide me|apa aja yang (jalan|ada)|what (runs|is running|'s running)|workload apa)\b`)))
	tourSubjectRE = regexp.MustCompile(ci(jsRE(`\b(cluster|klaster|namespace\w*|workload\w*|deploy\w*|service\w*|apa aja|what runs|onboard\w*)\b`)))
)

// WantsInvestigation: an explicit investigation request in a human mention.
func WantsInvestigation(text string) bool { return investigateRE.MatchString(text) }

// WantsTour: a newcomer's "what runs here": explain vocabulary AND a subject; an investigation wins.
func WantsTour(text string) bool {
	return !WantsInvestigation(text) && tourVerbRE.MatchString(text) && tourSubjectRE.MatchString(text)
}

// Rounds are the per-mention tool-round caps.
type Rounds struct{ Mention, Tour int }

// MentionBudget is the tool budget for one mention: (0, false) for an investigation (no cap), else
// (cap, true), the tour cap for a tour and the mention cap for the rest. Callers must test the
// bool, never `n == 0`: a configured cap of 0 is (0, true).
func MentionBudget(text string, r Rounds) (maxToolRounds int, capped bool) {
	if WantsInvestigation(text) {
		return 0, false
	}
	if WantsTour(text) {
		return r.Tour, true
	}
	return r.Mention, true
}
