// Package correlation joins alert groups: the group alert text (the investigation's input, byte-equal
// to TS agent/correlation/index.ts), subject families (cert-manager, node, pod-on-node) and the live
// call graph. Every failure to correlate fails open: no relation, today's separate thread.
package correlation

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// AlertItem is one alert of an Alertmanager group.
type AlertItem struct {
	Status      string            `json:"status,omitempty"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations,omitempty"`
	StartsAt    string            `json:"startsAt,omitempty"`
	EndsAt      string            `json:"endsAt,omitempty"`
}

// Subjects is what a group is about: the first of service/deployment/workload/app any alert carries.
type Subjects struct {
	Key    string   `json:"key"`
	Values []string `json:"values"`
}

// CommonLabels are the labels shared (same key and value) by every alert: the group's identity.
func CommonLabels(alerts []AlertItem) map[string]string {
	out := map[string]string{}
	if len(alerts) == 0 {
		return out
	}
	for k, v := range alerts[0].Labels {
		if every(alerts[1:], func(a AlertItem) bool { w, ok := a.Labels[k]; return ok && w == v }) {
			out[k] = v
		}
	}
	return out
}

// CommonAnnotationsOf is the annotations every alert agrees on, word for word (Alertmanager's own
// commonAnnotations is empty the moment a rule templates the subject into its text).
func CommonAnnotationsOf(alerts []AlertItem) map[string]string {
	out := map[string]string{}
	if len(alerts) == 0 || alerts[0].Annotations == nil {
		return out
	}
	for k, v := range alerts[0].Annotations {
		if every(alerts[1:], func(a AlertItem) bool { w, ok := a.Annotations[k]; return ok && w == v }) {
			out[k] = v
		}
	}
	return out
}

func every(alerts []AlertItem, f func(AlertItem) bool) bool {
	for _, a := range alerts {
		if !f(a) {
			return false
		}
	}
	return true
}

// subjectLabels never includes `job`: the scrape job is identical across a group.
var subjectLabels = []string{"service", "deployment", "workload", "app"}

// DistinctSubjects is nil when no alert carries any subject label. Values are sorted by UTF-16 unit
// order, as JS's default sort.
func DistinctSubjects(alerts []AlertItem) *Subjects {
	for _, key := range subjectLabels {
		seen, vals := map[string]bool{}, []string{}
		for _, a := range alerts {
			if v := a.Labels[key]; v != "" && !seen[v] {
				seen[v] = true
				vals = append(vals, v)
			}
		}
		if len(vals) > 0 {
			sort.Slice(vals, func(i, j int) bool { return cmp16(vals[i], vals[j]) < 0 })
			return &Subjects{Key: key, Values: vals}
		}
	}
	return nil
}

func cmp16(a, b string) int {
	x, y := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] != y[i] {
			return int(x[i]) - int(y[i])
		}
	}
	return len(x) - len(y)
}

// GroupIdentity is the label set to key a group on: Alertmanager's commonLabels, then groupLabels,
// then the intersection, then the first alert's labels. Never empty when there is an alert.
func GroupIdentity(commonLabels, groupLabels map[string]string, alerts []AlertItem) map[string]string {
	if len(commonLabels) > 0 {
		return commonLabels
	}
	if len(groupLabels) > 0 {
		return groupLabels
	}
	if c := CommonLabels(alerts); len(c) > 0 {
		return c
	}
	if len(alerts) > 0 && alerts[0].Labels != nil {
		return alerts[0].Labels
	}
	return map[string]string{}
}

var severityEmoji = map[string]string{"critical": "🔴", "warning": "🟡", "info": "🔵"}

// Labels that already have their own field, plus uid (unqueryable, changes on every restart).
var ownFieldLabels = map[string]bool{"alertname": true, "severity": true, "namespace": true, "pod": true, "container": true, "uid": true}

// clean cuts a rule pack's "\n  VALUE = 2\n  LABELS = map[...]" tail: JS /\n\s*(VALUE|LABELS)\s*=[\s\S]*$/
// with JS whitespace, then trim.
func clean(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' && noiseAt(s[i+1:]) {
			return jsstr.Trim(s[:i])
		}
	}
	return jsstr.Trim(s)
}

func noiseAt(rest string) bool {
	// \s* is greedy but backtracks, and neither keyword starts with whitespace, so skipping is exact.
	rest = strings.TrimLeftFunc(rest, jsstr.IsSpace)
	for _, w := range []string{"VALUE", "LABELS"} {
		if r, ok := strings.CutPrefix(rest, w); ok {
			return strings.HasPrefix(strings.TrimLeftFunc(r, jsstr.IsSpace), "=")
		}
	}
	return false
}

func pick(m map[string]string, k string) (string, bool) { v, ok := m[k]; return v, ok }

func first(m map[string]string, alerts []AlertItem, k, dflt string) string {
	if v, ok := pick(m, k); ok {
		return v
	}
	if len(alerts) > 0 {
		if v, ok := pick(alerts[0].Labels, k); ok {
			return v
		}
	}
	return dflt
}

// BuildGroupAlertText is the Slack text of a firing group AND the investigation's input. Fields
// are as TS buildGroupAlertText: a single alert reads like a per-alert message, a group lists the
// distinct pods (capped), and annotations that speak for one member only say "(1 of N)".
func BuildGroupAlertText(groupLabels map[string]string, alerts []AlertItem, commonAnnotations map[string]string) string {
	alertName, severity := first(groupLabels, alerts, "alertname", "Unknown"), first(groupLabels, alerts, "severity", "unknown")
	emoji, ok := severityEmoji[severity]
	if !ok {
		emoji = "⚪"
	}
	n := len(alerts)
	shown := commonAnnotations
	if len(shown) == 0 {
		shown = CommonAnnotationsOf(alerts)
	}
	ann, speaks := shown, len(shown) > 0 || n == 1
	if len(shown) == 0 && n > 0 {
		ann = alerts[0].Annotations
	}
	suffix := ""
	if !speaks {
		suffix = fmt.Sprintf(" (1 of %d)", n)
	}
	head := ":alert: *" + alertName + "*"
	if n > 1 {
		head += fmt.Sprintf(" — %d alerts", n)
	}
	lines := []string{head, "*Severity:* " + emoji + " `" + severity + "`"}
	if ann["summary"] != "" {
		lines = append(lines, "*Summary"+suffix+":* "+clean(ann["summary"]))
	}
	if ann["description"] != "" {
		lines = append(lines, "*Description"+suffix+":* "+clean(ann["description"]))
	}
	if ns := first(groupLabels, alerts, "namespace", ""); ns != "" {
		lines = append(lines, "*Namespace:* `"+ns+"`")
	}
	if s := DistinctSubjects(alerts); s != nil && len(s.Values) > 1 {
		lines = append(lines, fmt.Sprintf("*%s%ss (%d):* %s", strings.ToUpper(s.Key[:1]), s.Key[1:], len(s.Values), quoteAll(s.Values)))
	}
	lines = append(lines, podLines(alerts)...)
	shared := CommonLabels(alerts)
	for k, v := range groupLabels {
		shared[k] = v
	}
	if shared["container"] != "" {
		lines = append(lines, "*Container:* `"+shared["container"]+"`")
	}
	if at, ok := earliest(alerts); ok {
		lines = append(lines, fmt.Sprintf("*Firing since:* `%s` (unix: `%d`)", time.UnixMilli(at).UTC().Format("2006-01-02T15:04:05.000Z"), floorDiv(at, 1000)))
	}
	if l := leftoverLabels(shared); l != "" {
		lines = append(lines, "*Labels:* "+l)
	}
	return strings.Join(lines, "\n")
}

func quoteAll(vs []string) string {
	q := make([]string, len(vs))
	for i, v := range vs {
		q[i] = "`" + v + "`"
	}
	return strings.Join(q, ", ")
}

// podLines is the distinct pods, not one entry per alert: a rule firing per (pod, status) makes two
// alerts for one pod.
func podLines(alerts []AlertItem) []string {
	seen, pods := map[string]bool{}, []string{}
	for _, a := range alerts {
		if p := a.Labels["pod"]; p != "" && !seen[p] {
			seen[p] = true
			pods = append(pods, p)
		}
	}
	switch {
	case len(alerts) == 1 && len(pods) == 1:
		return []string{"*Pod:* `" + pods[0] + "`"}
	case len(pods) > 0:
		more := ""
		if len(pods) > 10 {
			more = fmt.Sprintf(" +%d more", len(pods)-10)
			pods = pods[:10]
		}
		return []string{fmt.Sprintf("*Affected pods (%d):* %s%s", len(seen), quoteAll(pods), more)}
	}
	return nil
}

func leftoverLabels(shared map[string]string) string {
	keys := []string{}
	for k, v := range shared {
		if v != "" && !ownFieldLabels[k] {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return localeLess(keys[i], keys[j]) })
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = "`" + k + "=" + shared[k] + "`"
	}
	return strings.Join(parts, " ")
}

// earliest is the smallest parseable startsAt: a malformed one is dropped, never an error (a NaN
// reaching toISOString throws in JS and would drop the alert).
func earliest(alerts []AlertItem) (int64, bool) {
	var best int64
	found := false
	for _, a := range alerts {
		if ms, ok := parseDate(a.StartsAt); ok && (!found || ms < best) {
			best, found = ms, true
		}
	}
	return best, found
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}
