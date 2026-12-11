package gitops

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/quantity"
)

// The pure half of the pre-merge checks (agent/gitops/preflight.ts): each takes what a source
// answered and says what a reviewer needs. INFORMATIVE ONLY: nothing here blocks a PR, and a source
// that was not read is `unknown`, never `ok`.

const (
	historyHours = 24
	// peakMargin: a new limit closer than this to the peak leaves no room for the next spike.
	peakMargin = 1.15
	mi         = 1048576
)

func check(name, status, detail string) sqsgitops.Check {
	return sqsgitops.Check{Name: name, Status: status, Detail: detail}
}

var historyName = fmt.Sprintf("Git changes (%d h)", historyHours)

func plural(n float64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// PodsCheck is the workload's pods by name prefix. Not ready is expected on a fix, so it is info.
func PodsCheck(raw, name string) sqsgitops.Check {
	const n = "Workload now"
	h, ok := SummarizePods(raw, name+"-")
	if !ok {
		return check(n, "unknown", "the pod listing could not be read")
	}
	if h.Total == 0 {
		return check(n, "warn", fmt.Sprintf("no pods named `%s-*` are running", name))
	}
	detail := fmt.Sprintf("%d/%d pods ready, %s restart%s", h.Ready, h.Total, jsstr.NumberString(h.Restarts), plural(h.Restarts, "", "s"))
	if h.NotReady == 0 {
		return check(n, "ok", detail)
	}
	return check(n, "info", detail)
}

// AlertsCheck is what Alertmanager holds on the workload: its namespace, its name in any label value.
func AlertsCheck(raw, namespace, name string) sqsgitops.Check {
	const n = "Firing alerts"
	var v struct{ Groups []any }
	if json.Unmarshal([]byte(raw), &v) != nil || v.Groups == nil {
		return check(n, "unknown", "Alertmanager's answer could not be read")
	}
	names := map[string]bool{}
	for _, g := range v.Groups {
		grp, _ := g.(map[string]any)
		alerts, _ := grp["alerts"].([]any)
		for _, a := range alerts {
			if label, ok := alertOn(a, namespace, name); ok {
				names[label] = true
			}
		}
	}
	if len(names) == 0 {
		return check(n, "ok", fmt.Sprintf("none on `%s/%s`", namespace, name))
	}
	list := make([]string, 0, len(names))
	for l := range names {
		list = append(list, l)
	}
	sort.Strings(list)
	return check(n, "info", strings.Join(list, ", "))
}

// alertOn is the alert's display name when it sits on the workload.
func alertOn(a any, namespace, name string) (string, bool) {
	alert, _ := a.(map[string]any)
	aName, isStr := alert["name"].(string)
	labels, _ := alert["labels"].(map[string]any)
	if !isStr || labels["namespace"] != namespace {
		return "", false
	}
	for _, l := range labels {
		if s, isS := l.(string); isS && (s == name || strings.HasPrefix(s, name+"-")) {
			if st, _ := alert["status"].(string); st != "" && st != "active" {
				return aName + " (" + st + ")", true
			}
			return aName, true
		}
	}
	return "", false
}

// HistoryCheck is the HelmRelease's commits in the window: someone else changing the same file is
// the conflict a merge would walk into.
func HistoryCheck(p sqsgitops.Payload) sqsgitops.Check {
	if !p.OK {
		return check(historyName, "unknown", "history not read: "+jsstr.Cut16(p.Reason, 120))
	}
	if p.Commits == nil { // TS: p.commits.length throws, and the caller's catch words it
		return check(historyName, "unknown", "not read: Cannot read properties of undefined (reading 'length')")
	}
	cs := *p.Commits
	if len(cs) == 0 {
		return check(historyName, "ok", "nobody else changed this HelmRelease")
	}
	var parts []string
	for _, c := range cs[:min(3, len(cs))] {
		first, _, _ := strings.Cut(c.Message, "\n")
		parts = append(parts, fmt.Sprintf("%s by %s: %s", jsstr.Cut16(c.SHA, 7), c.Author, jsstr.Cut16(first, 60)))
	}
	more := ""
	if len(cs) > 3 {
		more = fmt.Sprintf(" (+%d more)", len(cs)-3)
	}
	return check(historyName, "warn", fmt.Sprintf("%d commit%s — check it does not conflict: %s%s", len(cs), plural(float64(len(cs)), "", "s"), strings.Join(parts, "; "), more))
}

func miOf(b float64) string { return jsstr.NumberString(math.Floor(b/mi+0.5)) + "Mi" }

// PeakQuery is the PromQL for a container's peak working set over the last 7 days of recorded data.
func PeakQuery(namespace, workload, container string) string {
	return fmt.Sprintf(`max(max_over_time(container_memory_working_set_bytes{namespace="%s", pod=~"%s-.*", container="%s"}[7d]))`, namespace, workload, container)
}

// MemoryCheck is a limits.memory change against what the container really used: below its 7-day
// peak is the next OOMKill, within 15 % of it leaves no room.
func MemoryCheck(raw string, change sqsgitops.Change, container string) sqsgitops.Check {
	const n = "Memory limit vs peak"
	toS := jsString(change.To)
	to, isQty := quantity.Parse(toS)
	peak, hasPeak := peakOf(raw)
	switch {
	case !isQty:
		return check(n, "unknown", fmt.Sprintf("`%s` is not a quantity", toS))
	case !hasPeak:
		return check(n, "unknown", fmt.Sprintf("no working-set data for `%s` in the last 7 days", container))
	}
	pct := jsstr.NumberString(math.Floor((to/peak-1)*100 + 0.5))
	switch {
	case to < peak:
		return check(n, "warn", fmt.Sprintf("%s is BELOW `%s`'s 7-day peak working set %s — it would be OOMKilled at its next peak", toS, container, miOf(peak)))
	case to < peak*peakMargin:
		return check(n, "warn", fmt.Sprintf("%s is only %s%% above `%s`'s 7-day peak %s — little room for the next spike", toS, pct, container, miOf(peak)))
	}
	return check(n, "ok", fmt.Sprintf("%s vs `%s`'s 7-day peak %s (+%s%%)", toS, container, miOf(peak), pct))
}

// peakOf is result[0].value[1] of a Prometheus vector as a positive finite number.
func peakOf(raw string) (float64, bool) {
	var v struct {
		Result []struct {
			Value []any
		}
	}
	if json.Unmarshal([]byte(raw), &v) != nil || len(v.Result) == 0 || len(v.Result[0].Value) < 2 {
		return 0, false
	}
	var n float64
	switch x := v.Result[0].Value[1].(type) {
	case float64:
		n = x
	case string:
		var ok bool
		if n, ok = jsstr.ToNumber(x); !ok {
			return 0, false
		}
	default:
		return 0, false
	}
	return n, n > 0 && !math.IsInf(n, 0)
}

func jsString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return jsstr.NumberString(x)
	case int:
		return fmt.Sprint(x)
	}
	return fmt.Sprint(v)
}

// ImageCheck is an image change against its registry: a tag nobody pushed is ImagePullBackOff on the next rollout.
func ImageCheck(a ImageAnswer, image string) sqsgitops.Check {
	const n = "Image exists"
	switch a.Verdict {
	case ImageFound:
		return check(n, "ok", fmt.Sprintf("`%s` is in its registry", image))
	case ImageMissing:
		return check(n, "warn", fmt.Sprintf("`%s` does NOT exist in its registry (manifest 404) — the rollout would fail with ImagePullBackOff", image))
	}
	return check(n, "unknown", fmt.Sprintf("`%s` not checked: %s", image, a.Why))
}

type condition struct {
	Type, Status, Message, LastTransitionTime string
}

var spaces = regexp.MustCompile(`[` + jsstr.SpaceClass + `]+`)

// FluxReleaseCheck reads the HelmRelease object: will Flux apply a merge to it? Six releases sat
// Stalled from 9 to 23 Nov 2026, and a PR to any of them would have merged into nothing.
func FluxReleaseCheck(raw string, hr sqsgitops.HelmRef) sqsgitops.Check {
	const n = "Flux release"
	unread := check(n, "unknown", "the HelmRelease could not be read")
	var obj struct{ Spec, Status json.RawMessage }
	if json.Unmarshal([]byte(raw), &obj) != nil || !truthy(obj.Status) {
		return unread
	}
	id := fmt.Sprintf("`%s/%s`", hr.Namespace, hr.Name)
	var spec struct{ Suspend any }
	_ = json.Unmarshal(obj.Spec, &spec)
	if spec.Suspend == true {
		return check(n, "warn", id+" is suspended — Flux will not apply this merge until it is resumed")
	}
	var st struct{ Conditions []condition }
	_ = json.Unmarshal(obj.Status, &st)
	ready, stalled := find(st.Conditions, "Ready"), find(st.Conditions, "Stalled")
	switch {
	case stalled != nil && stalled.Status == "True":
		return check(n, "warn", fmt.Sprintf("%s is Stalled%s%s — Flux has stopped retrying it, so this merge is not applied until its failure count is reset", id, since(stalled), msgOf(stalled)))
	case ready != nil && ready.Status == "False":
		return check(n, "warn", fmt.Sprintf("%s is not Ready%s%s — the merge may not be applied", id, since(ready), msgOf(ready)))
	case ready != nil && ready.Status == "True":
		return check(n, "ok", id+" is Ready — Flux applies the merge")
	}
	status := "unknown"
	if ready != nil && ready.Status != "" {
		status = ready.Status
	}
	return check(n, "info", fmt.Sprintf("%s Ready=%s%s", id, status, msgOf(ready)))
}

func truthy(raw json.RawMessage) bool {
	switch strings.TrimSpace(string(raw)) {
	case "", "null", "false", "0", `""`:
		return false
	}
	return true
}

func find(cs []condition, t string) *condition {
	for i := range cs {
		if cs[i].Type == t {
			return &cs[i]
		}
	}
	return nil
}

func since(c *condition) string {
	if c == nil || c.LastTransitionTime == "" {
		return ""
	}
	return " since " + jsstr.Cut16(c.LastTransitionTime, 10)
}

func msgOf(c *condition) string {
	if c == nil || c.Message == "" {
		return ""
	}
	return ": " + jsstr.Cut16(spaces.ReplaceAllString(c.Message, " "), 120)
}

// PreflightNote is one Slack line under "PR opened": only what needs a look, so a clean PR adds nothing.
func PreflightNote(checks []sqsgitops.Check) string {
	var parts, unknown []string
	for _, c := range checks {
		switch c.Status {
		case "warn":
			parts = append(parts, fmt.Sprintf("⚠️ %s: %s", c.Name, c.Detail))
		case "unknown":
			unknown = append(unknown, c.Name)
		}
	}
	if len(unknown) > 0 {
		parts = append(parts, "❔ not checked: "+strings.Join(unknown, ", "))
	}
	if len(parts) == 0 {
		return ""
	}
	return "\n" + strings.Join(parts, "\n")
}
