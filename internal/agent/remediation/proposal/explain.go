package proposal

import (
	"regexp"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

var spaceRuns = regexp.MustCompile(`[` + jsstr.SpaceClass + `]+`)

func b2i(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// quoted is `v ? JSON.stringify(v) : 0`.
func quoted(v string) string {
	if v == "" {
		return "0"
	}
	return jsstr.Quote(v)
}

// ExplainGate is every check WorthProposing makes, on one line: for the log, not for the decision. On
// 2026-09-22 the log said only "no proposal call", and finding out WHY took a trip into Redis for the
// previous reply, which said "removal" where the pattern wanted "remove".
func ExplainGate(userText, reply, previousReply, offer string) string {
	fault := faultEvidence.FindString(stripNegated(reply))
	tail := jsstr.Tail16(jsstr.Trim(spaceRuns.ReplaceAllString(previousReply, " ")), 120)
	ellipsis := ""
	if jsstr.Len16(tail) == 120 {
		ellipsis = "…"
	}
	return "intent=" + b2i(actionIntent.MatchString(userText)) + " cleanup=" + b2i(cleanupIntent.MatchString(userText)) +
		" named=" + b2i(namesObject.MatchString(userText)) + " approval=" + b2i(isApproval(userText)) +
		" prevIntent=" + b2i(actionIntent.MatchString(previousReply)) + " offer=" + quoted(offer) +
		" fault=" + quoted(fault) + " capacity=" + b2i(capacityQuestion.MatchString(userText)) +
		" tour=" + b2i(guards.WantsTour(userText)) + ` prev="` + ellipsis + tail + `"`
}
