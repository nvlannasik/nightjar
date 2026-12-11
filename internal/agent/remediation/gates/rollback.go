package gates

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// A rollback undoes a change, so the change has to be ON RECORD: the thread's change timeline must
// show a spec-change on this Deployment, and the target must be the revision just before the newest
// one. Fails CLOSED: no timeline, or a rollout source that could not be read, means no card. A
// restart never qualifies (every image is :latest with pull policy Always, so undoing one reverts an
// annotation and pulls the same image). No tool calls, so recorded replay cannot diverge on it.

type revised struct {
	c changes.Change
	n float64
}

// revisions are the timeline's entries for this Deployment that pass keep and carry a finite revision.
// A change with no revision is absent in TS (Number(undefined) is NaN); Go cannot tell absent from "".
func revisions(tl *changes.ChangeTimeline, name string, keep func(changes.Change) bool) []revised {
	var out []revised
	if tl == nil {
		return nil
	}
	for _, c := range tl.Changes {
		if n, ok := finite(c.Revision); c.Revision != "" && ok && c.Workload == "Deployment/"+name && keep(c) {
			out = append(out, revised{c, n})
		}
	}
	return out
}

// SpecChangesOf is the Deployment's spec-changes, newest FIRST by revision NUMBER, never by
// timestamp: a rollback that reuses a ReplicaSet bumps the revision but keeps that ReplicaSet's old
// creationTimestamp. The MCP server's "current" is the highest revision number, and this agrees.
func SpecChangesOf(tl *changes.ChangeTimeline, name string) []changes.Change {
	rs := revisions(tl, name, func(c changes.Change) bool { return c.Kind == "spec-change" })
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].n > rs[j].n })
	out := make([]changes.Change, len(rs))
	for i, r := range rs {
		out[i] = r.c
	}
	return out
}

// newestRolloutRevisionOf covers every rollout entry of any kind: a restart creates a revision too,
// and "the restart didn't help, roll it back" is the common case. Only the TARGET (SpecChangesOf)
// stays spec-changes-only.
func newestRolloutRevisionOf(tl *changes.ChangeTimeline, name string) (float64, bool) {
	rs := revisions(tl, name, func(c changes.Change) bool { return c.Source == "rollout" })
	best := math.Inf(-1)
	for _, r := range rs {
		best = max(best, r.n)
	}
	return best, len(rs) > 0
}

// RollbackRefusal refuses a k8s_rollout_undo the timeline does not ground.
func RollbackRefusal(p Proposal, tl *changes.ChangeTimeline) string {
	if p.Action != "k8s_rollout_undo" {
		return ""
	}
	nsParam, nsIsStr := p.ToolParams["namespace"].(string)
	ns, name := lookup(p.ToolParams, "namespace"), lookup(p.ToolParams, "name")
	if tl == nil {
		return "There is no change timeline for this thread, and a rollback needs the change it undoes. Investigate the alert first — the timeline is collected then."
	}
	// A timeline is per-namespace, so a match in a DIFFERENT namespace is another tenant's workload.
	if !nsIsStr || tl.Namespace != nsParam {
		return fmt.Sprintf("This thread's change timeline is for `%s`, not `%s` — it cannot ground a rollback of `%s/%s`.", tl.Namespace, ns, ns, name)
	}
	var unread []string
	for _, u := range tl.Unread {
		if strings.HasPrefix(u, "rollout:") || strings.HasPrefix(u, "cluster:") {
			unread = append(unread, u)
		}
	}
	if len(unread) > 0 {
		return fmt.Sprintf("The rollout history could not be read for this thread (%s), so there is no recorded change to roll back.", strings.Join(unread, "; "))
	}
	cs := SpecChangesOf(tl, name)
	if len(cs) == 0 {
		return fmt.Sprintf("The change timeline records no change to `%s/%s` to undo — a rollback is only for a recent spec change that caused the fault.", ns, name)
	}
	newest := cs[0]
	n, _ := finite(newest.Revision)
	allowed := n - 1
	if allowed < 1 {
		return fmt.Sprintf("`%s/%s` revision %s is its first; there is no earlier revision to roll back to.", ns, name, newest.Revision)
	}
	if to, ok := p.ToolParams["to_revision"].(float64); ok && to == allowed {
		return ""
	}
	if to, ok := p.ToolParams["to_revision"].(int); ok && float64(to) == allowed {
		return ""
	}
	return fmt.Sprintf("The newest change to `%s/%s` is revision %s (%s); the revision before it is %s. Propose it again with to_revision: %s.",
		ns, name, newest.Revision, newest.At, jsstr.NumberString(allowed), jsstr.NumberString(allowed))
}

// rolloutFrom is the live revision a k8s_rollout_undo dry-run reports, ok=false when the result is
// not JSON or carries no number. JS Number() semantics: null is 0, "5" is 5, [5] is 5.
func rolloutFrom(dryRunResult string) (float64, bool) {
	var v any
	if json.Unmarshal([]byte(dryRunResult), &v) != nil {
		return 0, false
	}
	m := obj(v)
	if m == nil {
		return 0, false
	}
	n, ok := numberOf(m["fromRevision"])
	if _, present := m["fromRevision"]; !present || !ok || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

// RolloutFromRevision is the live revision a k8s_rollout_undo dry-run reports (cluster path and Flux
// preview alike); ok=false when it is not JSON, carries no number, or the number is not an integer.
func RolloutFromRevision(dryRunResult string) (int, bool) {
	n, ok := rolloutFrom(dryRunResult)
	if !ok || n != math.Trunc(n) || math.Abs(n) > 1<<53 {
		return 0, false
	}
	return int(n), true
}

// StaleRollbackRefusal runs AFTER the mandatory dry-run succeeds, never inside the tool-free gate:
// the dry-run's fromRevision is the one piece of LIVE evidence, and a "roll it back" hours later can
// find the Deployment moved past the timeline. It has no opinion without that number.
func StaleRollbackRefusal(p Proposal, tl *changes.ChangeTimeline, dryRunResult string) string {
	if p.Action != "k8s_rollout_undo" {
		return ""
	}
	from, ok := rolloutFrom(dryRunResult)
	if !ok || tl == nil {
		return ""
	}
	name := lookup(p.ToolParams, "name")
	newest, ok := newestRolloutRevisionOf(tl, name)
	if !ok || from == newest {
		return ""
	}
	return fmt.Sprintf("`%s/%s` is now at revision %s, past the timeline's newest recorded change (revision %s) — the timeline is stale; re-investigate before rolling back.",
		lookup(p.ToolParams, "namespace"), name, jsstr.NumberString(from), jsstr.NumberString(newest))
}

// RollbackDryRunSummary is the approval card's dry-run line for a cluster-path rollback, built from
// the dry-run's fields. An empty diff is said out loud. The error is a TS throw: invalid JSON, a
// null result, a null diff entry, or a diff that has a length but is not an array.
func RollbackDryRunSummary(dryRunResult string) (string, error) {
	var v any
	if err := json.Unmarshal([]byte(dryRunResult), &v); err != nil {
		return "", err
	}
	if v == nil {
		return "", errors.New("rollback dry-run is null")
	}
	d := obj(v)
	lines := []string{"no container image/env/args/resources/probes difference — the change is elsewhere in the pod template; review the ReplicaSets before approving"}
	switch diff := d["diff"].(type) {
	case []any:
		if len(diff) > 0 {
			lines = lines[:0]
		}
		for _, x := range diff {
			if x == nil {
				return "", errors.New("rollback dry-run diff entry is null")
			}
			m := obj(x)
			lines = append(lines, fmt.Sprintf("%s: %s → %s", lookup(m, "field"),
				changes.Short(lookup(m, "from"), 120), changes.Short(lookup(m, "to"), 120)))
		}
	case string:
		if diff != "" {
			return "", errors.New("rollback dry-run diff is not an array")
		}
	case map[string]any:
		if truthy(diff["length"]) {
			return "", errors.New("rollback dry-run diff is not an array")
		}
	}
	return strings.Join(append([]string{fmt.Sprintf("revision %s → %s", lookup(d, "fromRevision"), lookup(d, "toRevision"))}, lines...), "\n"), nil
}
