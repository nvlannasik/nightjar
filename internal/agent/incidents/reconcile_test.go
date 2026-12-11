package incidents

import (
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
)

const minute = time.Minute

var t0 = time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC)

func TestDecideReconcileTwoPasses(t *testing.T) {
	seen := &t0
	cases := []struct {
		state alerts.State
		at    *time.Time
		now   time.Time
		want  Action
	}{
		{alerts.StateCleared, nil, t0, ActConfirming},
		{alerts.StateCleared, seen, t0.Add(minute), ActConfirming},
		{alerts.StateCleared, seen, t0.Add(2 * minute), ActResolve},
		{alerts.StateFiring, seen, t0.Add(minute), ActReset},
		{alerts.StateFiring, nil, t0, ActSkip},
		{alerts.StateUnknown, seen, t0.Add(minute), ActSkip},
		{alerts.StateNone, seen, t0.Add(minute), ActSkip},
	}
	for i, c := range cases {
		if got := DecideReconcile(c.state, c.at, 2*minute, c.now); got != c.want {
			t.Errorf("case %d: %q want %q", i, got, c.want)
		}
	}
}

func TestAlertsReadable(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"groups":[]}`:                          true,
		`{"groups":[{"alerts":[]}],"omitted":0}`: true,
		`{"groups":[],"omitted":12}`:             false,
		`{"groups":[{}],"omitted":3}`:            false,
		`not json`:                               false,
		`{"summary":{}}`:                         false,
		`null`:                                   false,
		`{"groups":{}}`:                          false,
	} {
		if got := AlertsReadable(raw); got != want {
			t.Errorf("%s: %v", raw, got)
		}
	}
}

func TestParseStatusCommand(t *testing.T) {
	for _, s := range []string{"resolved", "fixed", "selesai", "beres", "aman", "sudah beres", "udah selesai"} {
		if ParseStatusCommand(s) != CmdResolved {
			t.Errorf("%q", s)
		}
	}
	for _, s := range []string{"reopen", "re-open", "reopened", "firing", "unresolved", "belum beres", "masih firing", "kambuh", "belum selesai", "masih belum fixed", "not resolved"} {
		if ParseStatusCommand(s) != CmdReopen {
			t.Errorf("%q", s)
		}
	}
	for _, s := range []string{"ok thanks", "done, thanks!", "why did this fire?", "kenapa alert ini muncul", "cek dulu ya", "restart the pod", "close the GitOps PR", "resolve this by scaling up"} {
		if ParseStatusCommand(s) != "" {
			t.Errorf("%q", s)
		}
	}
}

// JS \s is wider than RE2's: NBSP, \v, FEFF, U+2028/9 and the Unicode Zs all separate the words, so a
// phone keyboard's "not\u00a0resolved" is still a reopen and not a close.
func TestParseStatusCommandAcceptsJSWhitespace(t *testing.T) {
	for _, sep := range []string{"\u00a0", "\v", "\ufeff", "\u2028", "\u2029", "\u2003", "\u3000", "\u1680", "\u202f"} {
		if got := ParseStatusCommand("not" + sep + "resolved"); got != CmdReopen {
			t.Errorf("not%q resolved: %q", sep, got)
		}
		if got := ParseStatusCommand("still" + sep + "firing"); got != CmdReopen {
			t.Errorf("still%qfiring: %q", sep, got)
		}
		if got := ParseStatusCommand("sudah" + sep + sep + "beres"); got != CmdResolved {
			t.Errorf("sudah%q beres: %q", sep, got)
		}
		if got := ParseStatusCommand(sep + "resolved"); got != CmdResolved { // JS trim strips it too
			t.Errorf("leading %q: %q", sep, got)
		}
	}
}
