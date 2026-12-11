package proposal

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// fields reads a decoded model object the way the TS zod schemas do: a string is `z.string().min(1)`,
// an optional one is absent or such a string, and a number is `z.number().int()`. A failure is not an
// error to report, it is "this action does not parse", so every reader returns ok.
type fields map[string]any

func (f fields) str(k string) (string, bool) {
	s, ok := f[k].(string)
	return s, ok && s != ""
}

// opt is `s.optional()`: absent is fine (null was deleted before), present must be a non-empty string.
func (f fields) opt(k string) (s string, ok bool) {
	if _, there := f[k]; !there {
		return "", true
	}
	return f.str(k)
}

// optEnum is `z.enum([...]).optional()`: absent is "", present must be one of allowed.
func (f fields) optEnum(k string, allowed ...string) (string, bool) {
	if _, there := f[k]; !there {
		return "", true
	}
	return f.enum(k, allowed...)
}

func (f fields) enum(k string, allowed ...string) (string, bool) {
	s, ok := f.str(k)
	for _, a := range allowed {
		if ok && s == a {
			return s, true
		}
	}
	return "", false
}

// maxSafe is 2^53-1: zod 4's `.int()` only accepts safe integers.
const maxSafe = 9007199254740991

// integer is `z.number().int().min(min)`.
func (f fields) integer(k string, min float64) (float64, bool) {
	n, ok := f[k].(json.Number)
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseFloat(string(n), 64)
	if err != nil || v != math.Trunc(v) || math.Abs(v) > maxSafe || v < min {
		return 0, false
	}
	return v + 0, true // + 0: -0 is 0 in the JSON the MCP server gets
}

var (
	kindsAll    = []string{"deployment", "statefulset", "daemonset"}
	kindsScale  = []string{"deployment", "statefulset"}
	kindsOrphan = []string{"configmap", "service", "serviceaccount", "deployment", "statefulset"}
	resKeys     = []string{"cpu_request", "memory_request", "cpu_limit", "memory_limit"}
)

// builders maps each whitelisted action to its schema and card text. Adding an action is a fourth
// place beside the prompt list, the system prompt and the MCP server: ProposableActions pins it.
var builders = map[string]func(f fields, action string) *gates.Proposal{
	"k8s_rollout_restart": restart,
	"k8s_set_image":       setImage,
	"k8s_scale":           scale,
	"k8s_set_resources":   setResources,
	"k8s_delete_pod":      deletePod,
	"k8s_delete_orphan":   deleteOrphan,
	"k8s_cordon":          nodeOp,
	"k8s_uncordon":        nodeOp,
	"k8s_drain":           nodeOp,
	"vm_restart_service":  vmRestart,
	"k8s_rollout_undo":    rolloutUndo,
}

func restart(f fields, action string) *gates.Proposal {
	ns, ok1 := f.str("namespace")
	wl, ok2 := f.str("workload")
	kind, ok3 := f.optEnum("kind", kindsAll...)
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	if kind == "" {
		kind = "deployment"
	}
	return &gates.Proposal{Action: action, Namespace: ns, Name: wl,
		ToolParams: map[string]any{"namespace": ns, "name": wl, "kind": kind},
		Summary:    fmt.Sprintf("rolling restart of %s `%s/%s`", kind, ns, wl)}
}

func setImage(f fields, action string) *gates.Proposal {
	ns, ok1 := f.str("namespace")
	wl, ok2 := f.str("workload")
	kind, ok3 := f.enum("kind", kindsAll...)
	container, ok4 := f.opt("container")
	image, ok5 := f.str("image")
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
		return nil
	}
	params := map[string]any{"namespace": ns, "name": wl, "kind": kind, "image": image}
	in := ""
	if container != "" {
		params["container"] = container
		in = fmt.Sprintf("container `%s` in ", container)
	}
	return &gates.Proposal{Action: action, Namespace: ns, Name: wl, ToolParams: params,
		Summary: fmt.Sprintf("set image of %s%s `%s/%s` → `%s`", in, kind, ns, wl, image)}
}

// scale: min(0), not min(1), because zero is the reversible quarantine of a workload measured idle.
// This only stops zero being rejected before the evidence gate, the MCP server and a human see it.
func scale(f fields, action string) *gates.Proposal {
	ns, ok1 := f.str("namespace")
	wl, ok2 := f.str("workload")
	kind, ok3 := f.enum("kind", kindsScale...)
	n, ok4 := f.integer("replicas", 0)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return nil
	}
	p := &gates.Proposal{Action: action, Namespace: ns, Name: wl, Quarantine: n == 0,
		ToolParams: map[string]any{"namespace": ns, "name": wl, "kind": kind, "replicas": n}}
	if p.Quarantine {
		p.ToolParams["quarantine"] = true
		p.Summary = fmt.Sprintf("quarantine %s `%s/%s` → 0 replicas (reversible: scale back to restore)", kind, ns, wl)
	} else {
		p.Summary = fmt.Sprintf("scale %s `%s/%s` → %s replicas", kind, ns, wl, jsstr.NumberString(n))
	}
	return p
}

func setResources(f fields, action string) *gates.Proposal {
	ns, ok1 := f.str("namespace")
	wl, ok2 := f.str("workload")
	kind, ok3 := f.enum("kind", kindsAll...)
	container, ok4 := f.opt("container")
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return nil
	}
	params := map[string]any{"namespace": ns, "name": wl, "kind": kind}
	var changes []string
	for _, k := range resKeys {
		v, ok := f.opt(k)
		if !ok {
			return nil
		}
		if v != "" {
			params[k] = v
			changes = append(changes, k+"="+v)
		}
	}
	if len(changes) == 0 {
		return nil // naming the action while leaving every value unset is what failed
	}
	in := ""
	if container != "" {
		params["container"] = container
		in = fmt.Sprintf("container `%s` in ", container)
	}
	return &gates.Proposal{Action: action, Namespace: ns, Name: wl, ToolParams: params,
		Summary: fmt.Sprintf("update resources of %s%s `%s/%s` (%s)", in, kind, ns, wl, strings.Join(changes, ", "))}
}

func deletePod(f fields, action string) *gates.Proposal {
	ns, ok1 := f.str("namespace")
	pod, ok2 := f.str("pod")
	if !ok1 || !ok2 {
		return nil
	}
	return &gates.Proposal{Action: action, Namespace: ns, Name: pod,
		ToolParams: map[string]any{"namespace": ns, "pod": pod},
		Summary:    fmt.Sprintf("delete pod `%s/%s` (its controller recreates it)", ns, pod)}
}

// deleteOrphan has no secret and no persistentvolumeclaim, permanently: a Secret's backup IS its
// credentials and a PVC's manifest is not its data, so neither can be made reversible.
func deleteOrphan(f fields, action string) *gates.Proposal {
	ns, ok1 := f.str("namespace")
	name, ok2 := f.str("name")
	kind, ok3 := f.enum("kind", kindsOrphan...)
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	return &gates.Proposal{Action: action, Namespace: ns, Name: name,
		ToolParams: map[string]any{"namespace": ns, "name": name, "kind": kind},
		Summary:    fmt.Sprintf("delete abandoned %s `%s/%s` (manifest is backed up first — restore by re-applying it)", kind, ns, name)}
}

// nodeOp: nodes are cluster-scoped, so the proposal carries namespace "".
func nodeOp(f fields, action string) *gates.Proposal {
	node, ok := f.str("node")
	if !ok {
		return nil
	}
	summary := fmt.Sprintf("drain node `%s` (cordon, then evict its pods; DaemonSet pods stay)", node)
	switch action {
	case "k8s_cordon":
		summary = fmt.Sprintf("cordon node `%s` (no new pods are scheduled there; running pods stay)", node)
	case "k8s_uncordon":
		summary = fmt.Sprintf("uncordon node `%s` (it takes new pods again)", node)
	}
	return &gates.Proposal{Action: action, Name: node, ToolParams: map[string]any{"node": node}, Summary: summary}
}

func vmRestart(f fields, action string) *gates.Proposal {
	host, ok1 := f.str("host")
	unit, ok2 := f.str("unit")
	if !ok1 || !ok2 {
		return nil
	}
	return &gates.Proposal{Action: action, Name: host, ToolParams: map[string]any{"host": host, "unit": unit},
		Summary: fmt.Sprintf("restart `%s` on VM `%s` (systemctl restart, run by the VM's own agent)", unit, host)}
}

// rolloutUndo has no sha field at all: a model-supplied sha would be an unverified Git target, and
// on a Flux workload the agent picks the commit from its own change timeline.
func rolloutUndo(f fields, action string) *gates.Proposal {
	ns, ok1 := f.str("namespace")
	wl, ok2 := f.str("workload")
	_, ok3 := f.optEnum("kind", "deployment")
	rev, ok4 := f.integer("to_revision", 1)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return nil
	}
	return &gates.Proposal{Action: action, Namespace: ns, Name: wl,
		ToolParams: map[string]any{"namespace": ns, "name": wl, "kind": "deployment", "to_revision": rev},
		Summary:    fmt.Sprintf("roll back deployment `%s/%s` to revision %s", ns, wl, jsstr.NumberString(rev))}
}
