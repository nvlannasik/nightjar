package llm

import (
	"errors"
	"regexp"
	"strings"
)

// What a failed LLM call means to a PERSON: which backend, why, and what to do, never a stack.

// FailureKind classifies one backend failure.
type FailureKind string

// The kinds.
const (
	KindCredit      FailureKind = "credit"
	KindAuth        FailureKind = "auth"
	KindRateLimit   FailureKind = "rate-limit"
	KindTimeout     FailureKind = "timeout"
	KindUnavailable FailureKind = "unavailable"
	KindMalformed   FailureKind = "malformed"
	KindOther       FailureKind = "other"
)

// BackendFailure is one line per backend: what it said, with no stack.
type BackendFailure struct {
	Backend string
	Kind    FailureKind
	Summary string
}

// ws is what a JS `\s` matches (as jsSpace), for use inside a character class.
const ws = `\x09-\x0d \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`

var atLine = regexp.MustCompile(`^[` + ws + `]*at[` + ws + `]`)

// OneLine is the first line of an error without its stack, whitespace collapsed, cut to max runes
// with an ellipsis. The TS drops `at ...` lines; Go errors carry none, the rule stays.
func OneLine(err error, max int) string {
	raw := ""
	if err != nil {
		raw = err.Error()
	}
	first := raw
	for _, l := range strings.Split(raw, "\n") {
		if jsTrim(l) != "" && !atLine.MatchString(l) {
			first = l
			break
		}
	}
	s := strings.Join(strings.FieldsFunc(first, jsSpace), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}

const defaultOneLine = 180

var (
	creditRe      = regexp.MustCompile(`(?i)no credits remaining|insufficient[ _](balance|quota|credit|funds)|quota exceeded|billing|payment required|\b402\b|credit balance is too low`)
	authRe        = regexp.MustCompile(`(?i)invalid[ _]api[ _]key|unauthori[sz]ed|incorrect api key|\b401\b|\b403\b|permission denied`)
	rateRe        = regexp.MustCompile(`(?i)\b429\b|rate[ _-]?limit|too many requests`)
	timeoutRe     = regexp.MustCompile(`(?i)timed? ?out|timeout|deadline|ETIMEDOUT|ESOCKETTIMEDOUT|aborted`)
	unavailableRe = regexp.MustCompile(`(?i)ECONNREFUSED|ENOTFOUND|EAI_AGAIN|ECONNRESET|socket hang up|fetch failed|\b50[0-4]\b|bad gateway|service unavailable|overloaded`)
	malformedRe   = regexp.MustCompile(`(?i)tool calls? (written|as text)|empty (answer|response)|names a tool|malformed|not valid json`)
	// \b401\b|\b403\b is a deliberate divergence: TS has bare 401|403, which a UUID requestId in a
	// timeout text matches ~1.5% of the time and benches the backend for 30 min.
	terminalRe = regexp.MustCompile(`(?i)no credits remaining|insufficient_quota|insufficient credit|insufficient balance|payment required|\b402\b|quota exceeded|billing|invalid[ _]api[ _]key|unauthorized|\b401\b|\b403\b`)
)

// ClassifyFailure: literal wording first, codes second. A bare 429 is rate limiting, `429 no
// credits` is billing. A Go "<Label>: connection error" lands in other, as the SDK's
// "Connection error." does in TS.
func ClassifyFailure(reason string) FailureKind {
	for _, c := range []struct {
		re   *regexp.Regexp
		kind FailureKind
	}{
		{creditRe, KindCredit}, {authRe, KindAuth}, {rateRe, KindRateLimit},
		{timeoutRe, KindTimeout}, {unavailableRe, KindUnavailable}, {malformedRe, KindMalformed},
	} {
		if c.re.MatchString(reason) {
			return c.kind
		}
	}
	return KindOther
}

// IsTerminalFailure: a failure a retry cannot fix (credit, key). Wording, never the code alone: a
// bare 429 is ordinary rate limiting.
func IsTerminalFailure(reason string) bool { return terminalRe.MatchString(reason) }

// AllBackendsFailedError is returned when no backend on the chain answered. Its text has no stack.
type AllBackendsFailedError struct {
	Route    string
	Failures []BackendFailure
	Cause    error
}

func (e *AllBackendsFailedError) Error() string {
	parts := make([]string, len(e.Failures))
	for i, f := range e.Failures {
		parts[i] = f.Backend + ": " + f.Summary
	}
	if len(parts) == 0 {
		return "all LLM backends failed — none was usable"
	}
	return "all LLM backends failed — " + strings.Join(parts, "; ")
}

func (e *AllBackendsFailedError) Unwrap() error { return e.Cause }

var kindText = map[FailureKind]string{
	KindCredit: "is out of credit", KindAuth: "rejected its API key", KindRateLimit: "is rate limiting us",
	KindTimeout: "timed out", KindUnavailable: "could not be reached",
	KindMalformed: "answered with something unusable", KindOther: "failed",
}

// FailedWork is what a failed call was for.
type FailedWork string

// The kinds of work.
const (
	WorkAlert       FailedWork = "alert"
	WorkMention     FailedWork = "mention"
	WorkPostmortem  FailedWork = "postmortem"
	WorkLearn       FailedWork = "learn"
	WorkRemediation FailedWork = "remediation"
)

var workText = map[FailedWork]string{
	WorkAlert: "I could not investigate this alert", WorkMention: "I could not answer this",
	WorkPostmortem: "I could not draft the postmortem", WorkLearn: "I could not learn from this thread",
	WorkRemediation: "I could not handle this remediation",
}

func nextStep(failures []BackendFailure) string {
	kinds := map[FailureKind]bool{}
	for _, f := range failures {
		kinds[f.Kind] = true
	}
	switch {
	case len(kinds) == 1 && kinds[KindCredit]:
		return "Top up one of these backends, then mention me here (for example `@agent investigate`) to run it."
	case len(kinds) == 1 && kinds[KindRateLimit]:
		return "That usually passes within minutes — mention me here to try again."
	case kinds[KindCredit] || kinds[KindAuth]:
		return "Fix the backend account or key, then mention me here to run it again."
	}
	return "Mention me here to try again; if it keeps failing, the agent log has the details."
}

// UserFacingError is the Slack message for work that failed. For an alert it also says nothing was
// checked, so the alert still needs a person.
func UserFacingError(err error, work FailedWork) string {
	head := "⚠️ *" + workText[work] + "*"
	tail := ""
	if work == WorkAlert {
		tail = "Nothing about the alert was checked, so it still needs a look by a person."
	}
	var all *AllBackendsFailedError
	var parts []string
	if errors.As(err, &all) {
		why := "no LLM backend was usable."
		if len(all.Failures) > 0 {
			lines := make([]string, len(all.Failures))
			for i, f := range all.Failures {
				lines[i] = "• `" + f.Backend + "` " + kindText[f.Kind] + " — " + f.Summary
			}
			why = "every LLM backend I could use failed:\n" + strings.Join(lines, "\n")
		}
		parts = []string{head + " — " + why, tail, nextStep(all.Failures)}
	} else {
		parts = []string{head + " — an internal error: `" + OneLine(err, defaultOneLine) + "`.", tail, "Details are in the agent log."}
	}
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "\n")
}
