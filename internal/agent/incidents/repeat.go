package incidents

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// A recurrence: the same alert on the same subject, resolved within the last REPEAT_WINDOW_HOURS, is
// investigated again starting from what that incident concluded, with fewer iterations.

// h is Kubernetes' SafeEncodeString alphabet: no vowels, no 0/1/3, which keeps `node-exporter` and a
// static pod's `-raspi` from reading as a generated suffix.
const h = "[bcdfghjklmnpqrstvwxz2456789]"

var (
	deploymentPod = regexp.MustCompile(`^(.+)-` + h + `{6,10}-` + h + `{5}$`)
	generatedPod  = regexp.MustCompile(`^(.+)-` + h + `{5}$`)
	ordinalPod    = regexp.MustCompile(`^(.+)-\d+$`)
)

// WorkloadOf is the workload a pod belongs to, from its name: Deployment `<name>-<rs hash>-<5>`,
// DaemonSet/Job `<name>-<5>`, StatefulSet `<name>-<ordinal>`.
func WorkloadOf(pod string) string {
	for _, re := range []*regexp.Regexp{deploymentPod, generatedPod, ordinalPod} {
		if m := re.FindStringSubmatch(pod); m != nil {
			return m[1]
		}
	}
	return pod
}

// RepeatKey is what "the same subject" means: the node for a node alert; the services the group
// names; else the pod's workload; else the namespace. ok is false when nothing tells occurrences apart.
func RepeatKey(labels map[string]string, subjects []string) (key string, ok bool) {
	ns := labels["namespace"]
	switch {
	case labels["node"] != "" && labels["pod"] == "":
		return "node:" + labels["node"], true
	case len(subjects) > 0:
		s := slices.Clone(subjects)
		slices.Sort(s)
		return "svc:" + ns + "/" + strings.Join(s, ","), true
	case labels["pod"] != "":
		return "workload:" + ns + "/" + WorkloadOf(labels["pod"]), true
	case ns != "":
		return "ns:" + ns, true
	}
	return "", false
}

// PriorIncident is the earlier incident a recurrence starts from.
type PriorIncident struct {
	ID                    int64
	CreatedAt, ResolvedAt time.Time
	RootCause             string
}

// hoursAgo is Math.max(1, Math.round(hours)); JS rounds halves up.
func hoursAgo(d, now time.Time) int {
	return max(1, int(math.Floor(now.Sub(d).Hours()+0.5)))
}

// RepeatNotice opens a recurrence's investigation: data about our own past answer, and how to use it.
func RepeatNotice(p PriorIncident, now time.Time, maxIterations int) string {
	cause := jsstr.Cut16(jsTrim(collapseSpace(p.RootCause)), 700)
	return fmt.Sprintf("[RECURRENCE — this alert, on the same subject, was investigated %d h ago (incident #%d) "+
		"and resolved %d h ago. That investigation concluded:\n«%s»\n"+
		"It is a hypothesis from an earlier run, not evidence about now. Start from it: check with the fewest tool calls "+
		"whether the same cause holds — the same component, the same kind of numbers — and cite what you read now. If it "+
		"holds, say so plainly in Root Cause (\"same cause as incident #%d\"); if what you read contradicts it, say what "+
		"changed. This run has at most %d rounds of tool calls.]",
		hoursAgo(p.CreatedAt, now), p.ID, hoursAgo(p.ResolvedAt, now), cause, p.ID, maxIterations-1)
}

// RepeatLine is the thread line that says why this investigation is shorter.
func RepeatLine(p PriorIncident, now time.Time, maxIterations int) string {
	return fmt.Sprintf("♻️ *Recurrence* — the same alert on the same subject resolved %d h ago (incident #%d). "+
		"Starting from that root cause and checking it still holds — at most %d tool rounds instead of a full investigation.",
		hoursAgo(p.ResolvedAt, now), p.ID, maxIterations-1)
}

// collapseSpace is s.replace(/\s+/g, " ").
func collapseSpace(s string) string {
	var b strings.Builder
	inSpace := false
	for _, r := range s {
		if jsstr.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
			}
			inSpace = true
			continue
		}
		inSpace = false
		b.WriteRune(r)
	}
	return b.String()
}

var jsTrim = jsstr.Trim
