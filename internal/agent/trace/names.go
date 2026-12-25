// Package trace records every investigation into agent_events: its start, each LLM turn, each tool
// call and each gate decision, buffered per thread and written once when the run ends. The TS
// dashboard reads these rows during a rollback and replay reads both TS- and Go-recorded traces,
// so names, outcomes and payload keys equal TS exactly.
package trace

import (
	"regexp"
	"slices"
)

// GateNames is every gate the dashboard knows, verbatim from TS GATE_NAMES. The list is closed: the
// Harness page's rows are exactly this list. TS enforced it at compile time; Go cannot, so Gate
// logs an error for a name outside it (and still records it, as TS would at runtime).
var GateNames = []string{
	"no-evidence", "log-gap", "image-gap", "rca-completeness", "nudge-lost-rca", "scope-decline",
	"tool-budget", "iteration-ceiling", "deadline", "delegate",
	"placeholder", "injection", "repeat-call", "log-fanout", "scope-lock", "write-blocked",
	"confidence-cap", "cluster-cap", "template-echo", "fabricated-note", "runbook", "offer",
	"grounding", "rca-structure", "rca-preface", "unsafe-advice",
	"remediation-replacement", "remediation-quarantine", "remediation-orphan", "remediation-offer",
	"remediation-target", "remediation-resource-fault", "remediation-scale", "remediation-image",
	"remediation-kind", "remediation-rollback", "remediation-node", "remediation-other", "dry-run", "proposal",
}

// IsGate reports whether name is one of GateNames.
func IsGate(name string) bool { return slices.Contains(GateNames, name) }

var (
	gateSuffix = regexp.MustCompile(` (gate|guard)$`)
	spaces     = regexp.MustCompile(`\s+`)
)

// RefusalGate maps refusalFor's gate strings ("image gate", "replacement guard") to gate names.
func RefusalGate(gate string) string {
	name := "remediation-" + spaces.ReplaceAllString(gateSuffix.ReplaceAllString(gate, ""), "-")
	if IsGate(name) {
		return name
	}
	return "remediation-other"
}

// NudgeResolution is how a nudge's retry ended.
type NudgeResolution string

// The three fates TS records.
const (
	NudgeAccepted    NudgeResolution = "accepted"
	NudgeRestored    NudgeResolution = "restored"
	NudgeKeptEarlier NudgeResolution = "kept-earlier"
)
