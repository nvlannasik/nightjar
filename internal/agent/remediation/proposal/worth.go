package proposal

import (
	"regexp"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Every pattern is a JS regexp: \b and \w are ASCII, /i folds ASCII only (CaseFoldASCII), and `.` is
// anything but a JS line terminator and one UTF-16 unit wide (dot, for the two uses below).
func ci(p string) *regexp.Regexp { return regexp.MustCompile(jsstr.CaseFoldASCII(p)) }

// dot is a JS `.`: one UTF-16 unit that is not a line terminator, so never an astral rune.
const dot = `[^\n\r\x{2028}\x{2029}\x{10000}-\x{10FFFF}]`

var (
	// Verbs that ask for a change, English and Indonesian in one pattern because that is how the humans
	// here type. The Indonesian half matches STEMS with up to four leading characters, because the
	// affixes carry the request ("perbaiki" arrives as "diperbaiki").
	actionIntent = ci(`\b(restart|rollout|redeploy|deploy|scale|rollback|roll back|revert|delet(?:e[sd]?|ing|ion)|remov(?:e[sd]?|ing|al)|patch|set|change|switch|update|upgrade|downgrade|increase|decrease|raise|lower|bump|resize|fix|apply|reconcile)\b|\b\w{0,4}(ganti|ubah|hapus|naik|turun|tambah|kurang|perbaik|kembali|nyala|matikan|terap|jalan)\w*`)
	// What is left of a reply once negations are gone has to be an actual negative state.
	faultEvidence = ci(`\b(crashloop\w*|oomkill\w*|out of memory|imagepull\w*|errimagepull|createcontainer\w*|runcontainer\w*|invalidimagename|failedscheduling|unschedulable|evicted|backoff|node ?notready|not ready|unhealthy|degraded|unavailable|failing|failed|erroring|crashing|restarting|flapping|stuck|wedged|throttl\w*|saturat\w*|exhaust\w*|starv\w*|firing|disk pressure|memory pressure|timed out)\b`)
	// "ya" / "oke" / "go ahead": how a person approves something already on the table, at the start.
	affirmative = ci(`^(ya|iya|yoi|ok|oke|okay|sip|siap|boleh|setuju|lanjut|lanjutkan|gas|jalankan|yes|yep|yeah|sure|proceed|go|go ahead|do it)\b`)
	// Any of these anywhere and it is not an approval: "ya tapi jangan sekarang" agrees with the diagnosis.
	dissent = ci(`\b(jangan|tidak|nggak|ngga|gak|belum|batal|tunggu|nanti|cancel|no|don'?t|do not|stop|hold|wait)\b`)
	// "Clean up" is a REQUEST when it names what to clean up, and a QUESTION when it does not.
	cleanupIntent = ci(`\b(clean ?up|cleanup|get rid of|tidy up|purge|prune)\b|\b\w{0,4}(bersih|rapi|singkir|buang|musnah)\w*`)
	// A concrete object named in the message: backticked, holding a path separator.
	namesObject = regexp.MustCompile("`[^`\n]*/[^`\n]*`")
	// A cleanup or capacity QUESTION: its answer is a review list written in a broken cluster's vocabulary.
	capacityQuestion = ci(`\b(unused|orphan\w*|unclaimed|idle|wasted|waste|clean ?up|cleanup|cost|right` + dot + `?siz\w*|over` + dot + `?provision\w*|optimi[sz]\w*)\b|\b\w{0,4}(terpakai|kepake|pake|nganggur|menganggur|boros|hemat|sisa|numpuk)\w*`)
)

func isApproval(text string) bool {
	return affirmative.MatchString(jsstr.Trim(text)) && !dissent.MatchString(text)
}

// Worth is worthProposing's verdict. ByUser separates "a person named this action" from "the agent's own
// answer carried fault vocabulary": only the first is a reason to skip the replacement guard, and this is
// the only place that can tell them apart, so it is a field and never derived from the reason text.
type Worth struct {
	Propose bool
	Reason  string
	ByUser  bool
}

// WorthProposing is worthProposing: is this mention worth a proposal call at all? Deliberately asymmetric:
// a false positive costs one call that answers null, a false negative silently drops a legitimate fix, so
// every rule is a reason to SPEND the call. The alert path never asks: an alert firing IS the evidence.
// offer is the [OFFER] line of this reply ("" when none); previousReply is what the agent said one turn ago.
func WorthProposing(userText, reply string, isRca bool, previousReply, offer string) Worth {
	if isRca {
		return Worth{true, "RCA response — a fault was diagnosed", false}
	}
	if actionIntent.MatchString(userText) {
		return Worth{true, "the user asked for a change", true}
	}
	if cleanupIntent.MatchString(userText) && namesObject.MatchString(userText) {
		return Worth{true, "the user asked to clean up a named object", true}
	}
	// A human answering "ya" to an [OFFER], in this reply or the one before it, has made the request their
	// own: before the offer branch, which would report it as the model's (bench C11).
	prevOffer := loop.ParseOffer(previousReply)
	if isApproval(userText) && (offer != "" || prevOffer != "") {
		o := offer
		if o == "" {
			o = prevOffer
		}
		return Worth{true, "the user approved the agent's offer: " + o, true}
	}
	if offer != "" {
		return Worth{true, "the agent offered a change: " + offer, false}
	}
	// A model that forgot the [OFFER] line: an approval after a reply that carried a change verb.
	if isApproval(userText) && actionIntent.MatchString(previousReply) {
		return Worth{true, "the user approved the change proposed in the previous turn", true}
	}
	hit := faultEvidence.FindString(stripNegated(reply))
	if hit == "" {
		return Worth{false, "read-only question, no fault evidence in the answer", false}
	}
	// After a cleanup question the agent is reporting, not diagnosing; this false positive reaches a human
	// as an approval card for a workload they never named.
	if capacityQuestion.MatchString(userText) {
		return Worth{false, `capacity/cleanup question — "` + hit + `" is a review finding, not a fault to repair`, false}
	}
	if guards.WantsTour(userText) {
		return Worth{false, `cluster tour — "` + hit + `" is inventory, not a fault to repair`, false}
	}
	return Worth{true, `fault evidence in the answer ("` + hit + `")`, false}
}
