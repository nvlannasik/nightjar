package incidents

import (
	"encoding/json"
	"regexp"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// The pure half of incident reconciliation: the decision table, the readability gate and on-call's
// status command. Nothing here touches Postgres, Alertmanager or Slack.

// Action is what one reconcile pass does with one incident.
type Action string

// The four outcomes of DecideReconcile.
const (
	ActResolve    Action = "resolve"    // cleared, and confirmed cleared long enough: close it
	ActConfirming Action = "confirming" // first pass that saw it cleared: remember when, decide next pass
	ActReset      Action = "reset"      // firing again: forget any earlier cleared sighting
	ActSkip       Action = "skip"       // no usable evidence
)

// AlertsReadable is false for a response the sweeper must not act on: not JSON, no groups array, or
// truncated (`omitted` > 0). Absence from `groups` is what reads as recovery, so a capped response is
// no evidence: the alert that paged could be missing purely because it did not fit.
func AlertsReadable(raw string) bool {
	var p struct {
		Groups  []json.RawMessage `json:"groups"`
		Omitted any               `json:"omitted"`
	}
	if json.Unmarshal([]byte(raw), &p) != nil || p.Groups == nil {
		return false
	}
	n, isNum := p.Omitted.(float64)
	return !(isNum && n > 0)
}

// DecideReconcile needs the same answer twice, `confirm` apart: an alert re-firing inside its rule's
// `for:` window has not reached Alertmanager yet, so one cleared reading is also what a flap looks
// like. Unknown and none are inert.
func DecideReconcile(state alerts.State, clearedSeenAt *time.Time, confirm time.Duration, now time.Time) Action {
	switch {
	case state == alerts.StateFiring:
		if clearedSeenAt != nil {
			return ActReset
		}
		return ActSkip
	case state != alerts.StateCleared:
		return ActSkip
	case clearedSeenAt == nil:
		return ActConfirming
	case now.Sub(*clearedSeenAt) >= confirm:
		return ActResolve
	}
	return ActConfirming
}

// StatusCommand is on-call's word on an incident's status; "" is none.
type StatusCommand string

// The two status commands.
const (
	CmdResolved StatusCommand = "resolved"
	CmdReopen   StatusCommand = "reopen"
)

// Reopen is tested first so a negation wins: "belum selesai" and "unresolved" never read as a close.
// JS \b is ASCII-word based like RE2's; JS \s is NOT RE2's (it adds NBSP, \v, FEFF, U+2028/9 and the
// Unicode Zs), so it is jsstr.SpaceClass; (?i) matches the /i flag.
const statusSp = "[" + jsstr.SpaceClass + "]"

var (
	reopenRe   = regexp.MustCompile(`(?i)^(re-?opene?d?|firing|unresolved|not` + statusSp + `+resolved|still` + statusSp + `+firing|belum|masih|kambuh)\b`)
	resolvedRe = regexp.MustCompile(`(?i)^(sudah|udah)?` + statusSp + `*(resolved|fixed|selesai|beres|aman)\b`)
)

// ParseStatusCommand is deliberately narrow ("ok", "done", "close the PR" are not status reports) and
// deliberately not an LLM call: correcting the agent's state is the one message that must not be
// re-interpreted. Indonesian and English both.
func ParseStatusCommand(text string) StatusCommand {
	t := jsTrim(text)
	switch {
	case reopenRe.MatchString(t):
		return CmdReopen
	case resolvedRe.MatchString(t):
		return CmdResolved
	}
	return ""
}
