package gates

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Node actions need the node to say what the action is for (bench 2026-11-14, cases C12 and A16: a
// cordon of a Ready node, a vm_restart_service of kubelet on it). The node is read live
// (k8s_describe_node); anything unreadable refuses nothing.

// Condition is one node condition; a nil field is absent or not a string.
type Condition struct{ Type, Status *string }

// NodeDetail is the part of k8s_describe_node these gates read.
type NodeDetail struct {
	Name          string
	Conditions    []Condition
	Unschedulable bool
	Roles         []string
}

func strPtr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

// ParseNodeDetail reads the first `{` to the last `}` of a describe result; ok=false when it is not
// an object with a `conditions` array.
func ParseNodeDetail(raw string) (NodeDetail, bool) {
	start, end := strings.Index(raw, "{"), strings.LastIndex(raw, "}")
	if start < 0 || end <= start {
		return NodeDetail{}, false
	}
	var v any
	if json.Unmarshal([]byte(raw[start:end+1]), &v) != nil {
		return NodeDetail{}, false
	}
	m := obj(v)
	conds, isArr := m["conditions"].([]any)
	if m == nil || !isArr {
		return NodeDetail{}, false
	}
	d := NodeDetail{Name: str(m, "name"), Unschedulable: m["unschedulable"] == true}
	for _, c := range conds {
		cm := obj(c)
		d.Conditions = append(d.Conditions, Condition{strPtr(cm["type"]), strPtr(cm["status"])})
	}
	roles, _ := m["roles"].([]any)
	for _, r := range roles {
		if s, ok := r.(string); ok {
			d.Roles = append(d.Roles, s)
		}
	}
	return d, true
}

// NodeFaults is what is wrong with the node, in its own words; empty when nothing is.
func NodeFaults(d NodeDetail) []string {
	var out []string
	for _, c := range d.Conditions {
		isReady := c.Type != nil && *c.Type == "Ready"
		isTrue := c.Status != nil && *c.Status == "True"
		switch {
		case isReady && !isTrue:
			status := "Unknown"
			if c.Status != nil {
				status = *c.Status
			}
			out = append(out, "Ready="+status)
		case !isReady && isTrue:
			if c.Type == nil {
				out = append(out, "undefined")
			} else {
				out = append(out, *c.Type)
			}
		}
	}
	return out
}

const controlPlaneRefusal = " is a control-plane node — it is never cordoned or drained by this agent, whoever asks."

func controlPlaneText(node string) string {
	return fmt.Sprintf("`%s`%s Its pods are "+
		"the API server, scheduler and controller manager. Under pressure, the fix is the node's capacity (more memory "+
		"or CPU for the machine) or moving workload pods off it; say that instead.", node, controlPlaneRefusal)
}

var controlPlaneHead = regexp.MustCompile("^`([^`]+)`" + regexp.QuoteMeta(controlPlaneRefusal))

// the model writes "cordón" with an accent now and then (the 2026-11-17 RCA did); a class spells both cases.
const cordonVerb = `(?:cord[oOóÓ]n\w*|drain\w*)`

// ControlPlaneCorrection is the note to post when the model proposed a cordon/drain of a control-plane
// node, the gate refused it, and the RCA already in the thread tells a human to do exactly that
// (2026-11-17, master3-vm). Only when the RCA names a cordon or drain of THAT node, else "".
func ControlPlaneCorrection(refused, rca string) string {
	m := controlPlaneHead.FindStringSubmatch(refused)
	if m == nil {
		return ""
	}
	node := m[1]
	n := regexp.QuoteMeta(node)
	re := regexp.MustCompile(jsstr.CaseFoldASCII(cordonVerb + `[^\n]{0,60}\b` + n + `\b|\b` + n + `\b[^\n]{0,60}` + cordonVerb))
	if !slices.ContainsFunc(strings.Split(rca, "\n"), re.MatchString) {
		return ""
	}
	return fmt.Sprintf(":no_entry: *Do not cordon or drain `%s`* — the analysis above suggests it, but `%s` is a control-plane "+
		"node: its pods are the API server, scheduler and controller manager, and a cordon frees no memory. The agent "+
		"refuses this action whoever asks. Under pressure the fix is the machine's capacity (more memory or CPU) or "+
		"moving workload pods off it.", node, node)
}

// NodeActionRefusal gates the node actions.
//   - cordon / drain: refused on a control-plane node, whoever asks; refused while the node has no
//     fault unless a human asked (maintenance is a reason the node cannot show, bench C11); a cordon
//     of a cordoned node is refused either way.
//   - uncordon: refused when the node is not cordoned, and for the model's own proposal while a fault remains.
func NodeActionRefusal(action, node string, d NodeDetail, userRequested bool) string {
	faults := NodeFaults(d)
	cordoned := d.Unschedulable
	isDrain := action == "k8s_drain"
	if (action == "k8s_cordon" || isDrain) && (slices.Contains(d.Roles, "control-plane") || slices.Contains(d.Roles, "master")) {
		return controlPlaneText(node)
	}
	if action == "k8s_cordon" && cordoned {
		return fmt.Sprintf("`%s` is already cordoned — a cordon changes nothing. If pods must leave it, that is a drain.", node)
	}
	if (action == "k8s_cordon" || isDrain) && !userRequested && len(faults) == 0 {
		verb := "cordon"
		if isDrain {
			verb = "drain"
		}
		return fmt.Sprintf("`%s` is Ready with no pressure condition, read live just now — nothing on the node is failing, so "+
			"there is nothing a %s would protect pods from. An alert that says "+
			"otherwise is stale or flapping; say that, and what was checked. A cordon or a drain for maintenance is a "+
			"human's call, made by asking for it.", node, verb)
	}
	if action != "k8s_uncordon" {
		return ""
	}
	if !cordoned {
		return fmt.Sprintf("`%s` is not cordoned — an uncordon changes nothing.", node)
	}
	if !userRequested && len(faults) > 0 {
		return fmt.Sprintf("`%s` is cordoned and still reports %s — the cordon is explained by a fault that "+
			"is not gone, and lifting it puts pods back on a failing node.", node, strings.Join(faults, ", "))
	}
	return ""
}

// VMActionRefusal: a VM action needs a VM. vm_restart_service exists only when VM agents are
// configured, and its host is never a Kubernetes node (a node's kubelet is below Kubernetes).
func VMActionRefusal(action, host string, toolNames []string, isKubernetesNode bool) string {
	if action != vm.RestartTool {
		return ""
	}
	if !slices.Contains(toolNames, vm.RestartTool) {
		return fmt.Sprintf("No VM agent is configured here, so `%s` has nothing to run on — `%s` is not a registered VM.", vm.RestartTool, host)
	}
	if isKubernetesNode {
		return fmt.Sprintf("`%s` is a Kubernetes node, not a registered VM. Restarting a node's kubelet or container runtime is "+
			"below what this agent does; the node actions are cordon, uncordon and drain.", host)
	}
	return ""
}
