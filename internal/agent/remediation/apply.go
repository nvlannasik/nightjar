package remediation

import (
	"encoding/json"
	"math"
	"reflect"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/pkg/quantity"
	"github.com/nvlannasik/nightjar/pkg/redact"
)

// ExpectField is one value the live workload must show once Flux has applied a GitOps PR
// (migrations/016), in the change timeline's vocabulary: `replicas`, `<container>.image`,
// `<container>.env.KEY`, `<container>.resources.<requests|limits>.<cpu|memory>`,
// `<container>.command|args`, `<container>.readinessProbe|livenessProbe`, `container <name>`.
// `*` for the container means any container; `(none)` means absent. Value is a string or a number.
type ExpectField struct {
	Field string `json:"field"`
	Value any    `json:"value"`
}

// ApplyExpectation is what a PR set, as stored in remediation_checks.expect.
type ApplyExpectation struct {
	Fields []ExpectField `json:"fields"`
}

// Change is one entry of a PR's changes (the sqsgitops shape); To is a string or a number.
type Change struct {
	Field string
	To    any
}

// DiffEntry is one field of a rollout's pod-template diff, as the change timeline records it.
type DiffEntry struct{ Field, From string }

const absent = "(none)"

var resourceChange = regexp.MustCompile(`^(requests|limits)\.(cpu|memory)$`)

// ExpectFromChanges is the fields an open_pr writes (set_image, scale, set_resources), as their new
// values. Nil when the PR touches nothing of the kind, so no check waits for a value it could never read.
func ExpectFromChanges(changes []Change, container string) *ApplyExpectation {
	c := container
	if c == "" {
		c = "*"
	}
	var fields []ExpectField
	for _, ch := range changes {
		n := jsNumber(ch.To)
		switch to, isStr := ch.To.(string); {
		case ch.Field == "image" && isStr && to != "":
			fields = append(fields, ExpectField{c + ".image", to})
		case ch.Field == "replicas" && !math.IsNaN(n) && !math.IsInf(n, 0):
			fields = append(fields, ExpectField{"replicas", n})
		case resourceChange.MatchString(ch.Field):
			fields = append(fields, ExpectField{c + ".resources." + ch.Field, jsString(ch.To)})
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return &ApplyExpectation{fields}
}

// ExpectFromRevert: a revert PR restores the broken rollout's pod template, every field it changed back at `from`.
func ExpectFromRevert(diff []DiffEntry) *ApplyExpectation {
	var fields []ExpectField
	for _, d := range diff {
		// a hidden or redacted value can never match the live workload: leave the field out
		if d.Field != "" && !redact.Masked(d.Field, d.From) {
			fields = append(fields, ExpectField{d.Field, d.From})
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return &ApplyExpectation{fields}
}

// ApplyStatus is whether the live object shows what the PR set.
type ApplyStatus string

// The ApplyState answers. Unknown is a wait, never a verdict.
const (
	Applied ApplyStatus = "applied"
	NotYet  ApplyStatus = "not-yet"
	Unknown ApplyStatus = "unknown"
)

// jsDot is a JS regexp `.`: anything but a line terminator.
const jsDot = `[^\n\r\x{2028}\x{2029}]`

var (
	presenceRE = regexp.MustCompile(`^container (` + jsDot + `+)$`)
	resourceRE = regexp.MustCompile(`^resources\.(requests|limits)\.(` + jsDot + `+)$`)
)

// ApplyState is whether a workload's live object (k8s_get_resource output) shows every value the PR
// set: the merge AND the Flux sync, which is what "applied" has to mean before a verdict can be about
// the change. Unknown when the object cannot be read, or a field is one this side cannot read.
func ApplyState(expect ApplyExpectation, raw string) ApplyStatus {
	var top any
	if json.Unmarshal([]byte(raw), &top) != nil {
		return Unknown
	}
	var spec map[string]any
	switch s := obj(top)["spec"].(type) {
	case map[string]any:
		spec = s
	case []any: // an array is a truthy object in JS with no keys of ours
		spec = map[string]any{}
	default:
		return Unknown
	}
	if len(expect.Fields) == 0 {
		return Unknown
	}
	containers, haveContainers := obj(obj(spec["template"])["spec"])["containers"].([]any)
	for _, f := range expect.Fields {
		if f.Field == "replicas" {
			if r, ok := spec["replicas"].(float64); !ok || r != jsNumber(f.Value) {
				return NotYet
			}
			continue
		}
		if !haveContainers {
			return Unknown
		}
		if st := checkContainerField(f, containers); st != Applied {
			return st
		}
	}
	return Applied
}

func checkContainerField(f ExpectField, containers []any) ApplyStatus {
	if m := presenceRE.FindStringSubmatch(f.Field); m != nil {
		have := absent
		for _, c := range containers {
			if obj(c)["name"] == m[1] {
				have = "present"
			}
		}
		return statusOf(have == f.Value)
	}
	name, rest, hasDot := strings.Cut(f.Field, ".")
	if !hasDot {
		return Unknown
	}
	same := false
	for _, c := range candidates(containers, name) {
		live, ok := containerField(c, rest)
		if !ok {
			return Unknown
		}
		same = same || sameValue(f.Field, live, f.Value)
	}
	return statusOf(same)
}

func statusOf(applied bool) ApplyStatus {
	if applied {
		return Applied
	}
	return NotYet
}

// candidates are the containers a field names: all of them for `*`, else the first of that name. A nil
// entry is "no such container", which reads as absent.
func candidates(containers []any, name string) []map[string]any {
	var out []map[string]any
	for _, c := range containers {
		if name == "*" {
			out = append(out, orEmpty(obj(c)))
		} else if obj(c)["name"] == name {
			return []map[string]any{orEmpty(obj(c))}
		}
	}
	if name == "*" {
		return out
	}
	return []map[string]any{nil}
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// containerField is one field of a live container, rendered as the timeline renders it; `(none)` when
// absent. ok=false is a field this side cannot read.
func containerField(c map[string]any, rest string) (any, bool) {
	if c == nil {
		return absent, true
	}
	nullish := func(v any) any {
		if v == nil {
			return absent
		}
		return v
	}
	switch rest {
	case "image", "command", "args", "readinessProbe", "livenessProbe":
		return nullish(c[rest]), true
	}
	if name, isEnv := strings.CutPrefix(rest, "env."); isEnv {
		envs, _ := c["env"].([]any)
		for _, e := range envs {
			if em := obj(e); em["name"] == name {
				return envValue(em), true
			}
		}
		return absent, true
	}
	if r := resourceRE.FindStringSubmatch(rest); r != nil {
		return nullish(obj(obj(c["resources"])[r[1]])[r[2]]), true
	}
	return nil, false
}

// envValue is the same rendering as the timeline's: a secret's value is never read, only its source.
func envValue(e map[string]any) string {
	if v, ok := e["value"]; ok {
		return jsString(v)
	}
	f := obj(e["valueFrom"])
	switch {
	case truthy(f["secretKeyRef"]):
		r := obj(f["secretKeyRef"])
		return "secret:" + lookup(r, "name") + "/" + lookup(r, "key")
	case truthy(f["configMapKeyRef"]):
		r := obj(f["configMapKeyRef"])
		return "configmap:" + lookup(r, "name") + "/" + lookup(r, "key")
	case truthy(f["fieldRef"]):
		return "field:" + lookup(obj(f["fieldRef"]), "fieldPath")
	}
	return "(from source)"
}

// sameValue is equal as the runtime would read them: canonical images, quantities by value, JSON
// regardless of key order.
func sameValue(field string, live, want any) bool {
	switch live.(type) {
	case map[string]any, []any:
		var w any
		return json.Unmarshal([]byte(jsString(want)), &w) == nil && reflect.DeepEqual(live, w)
	}
	a, b := jsString(live), jsString(want)
	switch {
	case a == b:
		return true
	case strings.HasSuffix(field, ".image") && a != absent && b != absent:
		return gates.CanonicalImage(a) == gates.CanonicalImage(b)
	case strings.Contains(field, ".resources."):
		qa, okA := quantity.Parse(a)
		qb, okB := quantity.Parse(b)
		return okA && okB && math.Abs(qa-qb) < 1e-9*math.Max(1, math.Abs(qb))
	}
	return false
}
