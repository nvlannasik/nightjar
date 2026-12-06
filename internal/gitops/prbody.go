package gitops

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

var (
	slugRun   = regexp.MustCompile(`[^a-zA-Z0-9]+`)
	lineBreak = regexp.MustCompile(`[\r\n]+`)
)

// slug is a branch-name fragment: runs of non-alphanumerics become "-", trimmed, lower-cased.
func slug(s string) string {
	return strings.ToLower(strings.Trim(slugRun.ReplaceAllString(s, "-"), "-"))
}

// cutUTF16 keeps the first n UTF-16 code units of s, as JavaScript's slice(0, n) does. A pair
// split by the cut is dropped whole: Go cannot hold the lone surrogate JavaScript would leave.
func cutUTF16(s string, n int) string {
	units := 0
	for i, r := range s {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		if units+w > n {
			return s[:i]
		}
		units += w
	}
	return s
}

// prTitle is a short, scannable title derived from the structured change, not the agent's card.
func prTitle(req sqsgitops.Request) string {
	wl := req.HelmRelease.Name
	if len(req.Changes) > 0 {
		to := str(req.Changes[0].To)
		switch req.Action {
		case "set_image":
			if tag, ok := TagOf(to); ok {
				to = tag
			}
			return fmt.Sprintf("Remediation: bump `%s` image to %s", wl, to)
		case "scale":
			return fmt.Sprintf("Remediation: scale `%s` to %s replicas", wl, to)
		}
	}
	if req.Action == "set_resources" {
		return fmt.Sprintf("Remediation: update `%s` resources", wl)
	}
	return fmt.Sprintf("Remediation: `%s`", wl)
}

var checkMark = map[string]string{"ok": "✅", "warn": "⚠️", "info": "ℹ️", "unknown": "❔"}

// cell is one line of plain text for a table cell: no newline (ends the row), no bare pipe
// (ends the cell), at most max UTF-16 code units.
func cell(s string, max int) string {
	return cutUTF16(strings.ReplaceAll(lineBreak.ReplaceAllString(s, " "), "|", `\|`), max)
}

const maxChecks = 10

// checksSection renders the agent's pre-merge checks as a table, or "" when it sent none. The
// body is a message from another process: an entry with an unknown status is dropped, the rest
// is escaped, flattened and capped (60/300 characters, 10 rows). The table never acts on them.
func checksSection(inc *sqsgitops.Incident) string {
	if inc == nil {
		return ""
	}
	var rows []string
	for _, c := range inc.Checks {
		mark, ok := checkMark[c.Status]
		if !ok {
			continue
		}
		if len(rows) == maxChecks {
			break
		}
		rows = append(rows, fmt.Sprintf("| %s | %s | %s |", mark, cell(c.Name, 60), cell(c.Detail, 300)))
	}
	if len(rows) == 0 {
		return ""
	}
	head := []string{"", "#### Pre-merge checks", "_Read by the agent when this PR was approved — the state may have moved since._", "", "| | Check | Result |", "|---|---|---|"}
	return strings.Join(append(head, rows...), "\n")
}

const addedFromBaseNote = "\n> ℹ️ This value wasn't overridden in the overlay yet — it was only in **base**. Added it to the overlay to override base **for this environment only**."

// prBody is the structured PR body: what and where, a change table, a collapsible diff,
// the pre-merge checks and provenance.
func prBody(req sqsgitops.Request, res EditResult) string {
	rows := make([]string, len(req.Changes))
	for i, c := range req.Changes {
		rows[i] = fmt.Sprintf("| `%s` | `%s` | `%s` |", c.Field, str(c.From), str(c.To))
	}
	container, thread, note := "", "", ""
	if req.Container != "" {
		container = " · **Container:** `" + req.Container + "`"
	}
	if res.AddedFromBase {
		note = addedFromBaseNote
	}
	lines := []string{
		fmt.Sprintf("### 🔧 Automated remediation — `%s`", req.HelmRelease.Name),
		"",
		fmt.Sprintf("**Workload:** Flux HelmRelease `%s/%s`%s", req.HelmRelease.Namespace, req.HelmRelease.Name, container),
		fmt.Sprintf("**File:** `%s` · **values key:** `%s`%s", res.Path, res.ValuesKey, note),
	}
	if inc := req.Incident; inc != nil {
		if inc.ThreadURL != "" {
			thread = "\n\n**Incident thread:** " + inc.ThreadURL
		}
		if inc.Summary != "" {
			lines = append(lines, "**Why:** "+cell(inc.Summary, 500))
		}
	}
	lines = append(lines, "", "| Field | From | To |", "|-------|------|----|", strings.Join(rows, "\n"), "",
		"<details><summary>Diff</summary>", "", "```diff", res.Diff, "```", "", "</details>",
		checksSection(req.Incident), thread, "", "---",
		"_Proposed by the **DevOps AI agent** after an incident investigation. Review & merge to apply — Flux reconciles the cluster after merge._")
	return strings.Join(lines, "\n")
}
