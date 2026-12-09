package guards

import (
	"regexp"
	"strings"
)

// severityRE is SEVERITY_PATTERN (utils/slack/blocks.ts). The optional emoji prefix only moves the
// start of a match, never decides one, so it is dropped; the lookahead `(?![|\w])` after an
// optional `]` is "next is `]`, or not `|` / a word char", which is the consuming tail.
var severityRE = regexp.MustCompile(ci(`severity[^a-zA-Z\n]{0,10}[:` + "`" + `]` + sp + `*[` + "`" + `*]?` + sp + `*\[?(?:critical|high|medium|low)(?:\]|[^|\w]|\z)`))

type requiredSection struct {
	label, consumer string
	present         func(rca string) bool
}

var required = []requiredSection{
	{"Severity", "the card header and `incidents.severity`", func(r string) bool { return severityRE.MatchString(units(r)) }},
	{"Recommended Actions", "the remediation step, which reads the Immediate line and nothing else", func(r string) bool { return extractSection(r, "Recommended Actions") != "" }},
	{"Confidence", "the on-call notification on a Low rating, and `incidents.confidence`", func(r string) bool { return ParseConfidence(r) != "unknown" }},
}

// RcaGaps are the required sections this answer does not have, in template order (never nil).
func RcaGaps(rca string) []string {
	out := []string{}
	for _, s := range required {
		if !s.present(rca) {
			out = append(out, s.label)
		}
	}
	return out
}

// RcaGapNotice names what is missing and what each missing piece was for, then asks for the WHOLE
// answer back: the reply replaces the held one.
func RcaGapNotice(missing []string) string {
	var named []string
	for _, s := range required {
		for _, m := range missing {
			if m == s.label {
				named = append(named, s.label+" — "+s.consumer)
				break
			}
		}
	}
	return "[INCOMPLETE RCA — your answer is missing: " + strings.Join(named, "; ") + ". The investigation is finished and this is " +
		"not a request for more tool calls: everything needed is already in this thread. Post the " +
		"COMPLETE RCA again, every section of the template in order, with the missing ones filled from " +
		"what you already found. Send the whole answer, not only the missing parts — this reply " +
		"replaces the previous one rather than being added to it. Do not shorten the sections you " +
		"already wrote, and do not invent a finding to fill a section: Severity is your own judgement " +
		"of the impact you measured, and Confidence is how well the evidence you cited supports the " +
		"conclusion.]"
}
