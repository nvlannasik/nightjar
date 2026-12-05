// Package vmagent is the VM agent protocol: the VM pulls (heartbeat, claim, result), each call
// carrying that VM's bearer token. Mirrors devops-ai-agent/vm-agent/devops-vm-agent.py and
// src/app/vm-routes.ts. Key order is the Python producer's.
package vmagent

// Action kinds a claim can carry.
const (
	ActionRestart = "restart"
	ActionJournal = "journal"
)

// Result statuses.
const (
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusRefused   = "refused"
)

// Heartbeat is POST /vm/heartbeat. Version is a string ("5"). JournalUnits arrives from
// version 5, Cluster/Node from version 4 (absent on a standalone host), Snapshot from version 3.
type Heartbeat struct {
	Units        []string  `json:"units"`
	JournalUnits []string  `json:"journalUnits,omitempty"`
	Version      string    `json:"version"`
	Snapshot     *Snapshot `json:"snapshot,omitempty"`
	Cluster      string    `json:"cluster,omitempty"`
	Node         string    `json:"node,omitempty"`
}

// ClaimedAction is the body of POST /vm/actions/claim (204 when nothing is pending). A journal
// read carries Lines and maybe SinceMinutes, which precede id/unit/action on the wire.
type ClaimedAction struct {
	Lines        int    `json:"lines,omitempty"`
	SinceMinutes int    `json:"sinceMinutes,omitempty"`
	ID           int64  `json:"id"`
	Unit         string `json:"unit"`
	Action       string `json:"action"`
}

// ActionResult is the body of POST /vm/actions/<id>/result. A restart reports Active and the
// last journal lines; a journal read reports Unit, the redacted Journal and Error; a refusal
// only Status and Unit. ExitCode, Active, Journal and Error are pointers: 0 and "" are values.
type ActionResult struct {
	Status   string  `json:"status"`
	ExitCode *int    `json:"exitCode,omitempty"`
	Unit     string  `json:"unit,omitempty"`
	Active   *string `json:"active,omitempty"`
	Journal  *string `json:"journal,omitempty"`
	Error    *string `json:"error,omitempty"`
}
