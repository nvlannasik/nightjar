package write

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/capacity"
)

// What a drain decides before it writes anything: which pods it leaves, which volumes pin a pod
// to this node, and whether the rest fits on the other schedulable nodes.

type podContainer struct {
	Resources struct {
		Requests map[string]string `json:"requests"`
	} `json:"resources"`
}

type podVolume struct {
	Name string `json:"name"`
	PVC  *struct {
		ClaimName string `json:"claimName"`
	} `json:"persistentVolumeClaim"`
	Ephemeral json.RawMessage `json:"ephemeral"`
}

type podObj struct {
	Metadata struct {
		Namespace       string            `json:"namespace"`
		Name            string            `json:"name"`
		Annotations     map[string]string `json:"annotations"`
		OwnerReferences []struct {
			Kind string `json:"kind"`
		} `json:"ownerReferences"`
	} `json:"metadata"`
	Spec struct {
		NodeName       string         `json:"nodeName"`
		Containers     []podContainer `json:"containers"`
		InitContainers []podContainer `json:"initContainers"`
		Volumes        []podVolume    `json:"volumes"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

type pvObj struct {
	Spec struct {
		ClaimRef *struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"claimRef"`
		NodeAffinity *struct {
			Required *struct {
				Terms []selectorTerm `json:"nodeSelectorTerms"`
			} `json:"required"`
		} `json:"nodeAffinity"`
	} `json:"spec"`
}

func (p podObj) key() string { return p.Metadata.Namespace + "/" + p.Metadata.Name }

func (p podObj) isFinished() bool { return p.Status.Phase == "Succeeded" || p.Status.Phase == "Failed" }

// leftInPlace is a pod a drain does not touch: its DaemonSet would put it straight back, it is a
// static (mirror) pod, or it has finished.
func (p podObj) leftInPlace() bool {
	_, mirror := p.Metadata.Annotations["kubernetes.io/config.mirror"]
	return slices.ContainsFunc(p.Metadata.OwnerReferences, func(o struct {
		Kind string `json:"kind"`
	}) bool {
		return o.Kind == "DaemonSet"
	}) || mirror || p.isFinished()
}

// claims are the PVC names a pod mounts, including the one a generic ephemeral volume creates
// (<pod>-<volume>).
func (p podObj) claims() []string {
	var out []string
	for _, v := range p.Spec.Volumes {
		switch {
		case v.PVC != nil && v.PVC.ClaimName != "":
			out = append(out, v.PVC.ClaimName)
		case len(v.Ephemeral) > 0 && string(v.Ephemeral) != "null" && v.Name != "":
			out = append(out, p.Metadata.Name+"-"+v.Name)
		}
	}
	return out
}

type pinnedPod struct {
	Pod   string `json:"pod"`
	Claim string `json:"claim"`
}

// pinningClaim is the claim that pins a pod here: its PV's node affinity is satisfied by none of
// the other schedulable nodes.
func pinningClaim(p podObj, pvByClaim map[string]pvObj, others []nodeObj) string {
	for _, claim := range p.claims() {
		pv := pvByClaim[p.Metadata.Namespace+"/"+claim]
		if pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
			continue
		}
		terms := pv.Spec.NodeAffinity.Required.Terms
		if len(terms) > 0 && !slices.ContainsFunc(others, func(n nodeObj) bool { return nodeMatchesTerms(n, terms) }) {
			return claim
		}
	}
	return ""
}

type resReq struct{ cpu, mem float64 }

func (a resReq) add(b resReq) resReq { return resReq{a.cpu + b.cpu, a.mem + b.mem} }

func requestsOf(c podContainer) resReq {
	var r resReq
	if v := capacity.ParseCPU(c.Resources.Requests["cpu"]); v != nil {
		r.cpu = *v
	}
	if v := capacity.ParseMem(c.Resources.Requests["memory"]); v != nil {
		r.mem = *v
	}
	return r
}

// podRequests is what the scheduler reserves for a pod: the containers' requests summed, or the
// largest init container's if that is bigger.
func podRequests(p podObj) resReq {
	var main resReq
	for _, c := range p.Spec.Containers {
		main = main.add(requestsOf(c))
	}
	out := main
	for _, c := range p.Spec.InitContainers {
		r := requestsOf(c)
		out = resReq{math.Max(out.cpu, r.cpu), math.Max(out.mem, r.mem)}
	}
	return out
}

// toFixed is Number.prototype.toFixed: the exact binary value rounded half up.
func toFixed(x float64, digits int) string {
	scale := new(big.Float).SetPrec(200).SetFloat64(math.Pow10(digits))
	v := new(big.Float).SetPrec(200).SetFloat64(x)
	v.Mul(v, scale).Add(v, big.NewFloat(0.5))
	n, _ := v.Int(nil) // truncation == floor for the non-negative sizes this prints
	s := n.String()
	for len(s) <= digits {
		s = "0" + s
	}
	return s[:len(s)-digits] + "." + s[len(s)-digits:]
}

func fmtMem(b float64) string {
	if b >= 1<<30 {
		return toFixed(b/(1<<30), 1) + "Gi"
	}
	return strconv.FormatFloat(math.Floor(b/(1<<20)+0.5), 'f', -1, 64) + "Mi"
}

func fmtCPU(c float64) string {
	if c >= 1 {
		return toFixed(c, 2) + " cores"
	}
	return strconv.FormatFloat(math.Floor(float64(c*1000)+0.5), 'f', -1, 64) + "m"
}

type drainPlan struct {
	toEvict      []podObj
	skipped      []string
	pinned       []pinnedPod
	moving, free resReq
}

// classify splits the pods on node into the ones a drain leaves, the ones their volume pins, and
// the ones it evicts.
func classify(pods []podObj, node string, pvs []pvObj, others []nodeObj) drainPlan {
	byClaim := map[string]pvObj{}
	for _, pv := range pvs {
		if ref := pv.Spec.ClaimRef; ref != nil && ref.Namespace != "" && ref.Name != "" {
			byClaim[ref.Namespace+"/"+ref.Name] = pv
		}
	}
	plan := drainPlan{skipped: []string{}, pinned: []pinnedPod{}}
	for _, p := range pods {
		if p.Spec.NodeName != node {
			continue
		}
		if p.leftInPlace() {
			plan.skipped = append(plan.skipped, p.key())
		} else if claim := pinningClaim(p, byClaim, others); claim != "" {
			plan.pinned = append(plan.pinned, pinnedPod{p.key(), claim})
		} else {
			plan.toEvict = append(plan.toEvict, p)
		}
	}
	return plan
}

// freeRoom is what the other schedulable nodes have left: allocatable minus what every unfinished
// pod on them requests. Unreadable is not zero: say so, rather than refuse with a "0Mi free" that
// reads as a full cluster.
func freeRoom(pods []podObj, node string, others []nodeObj) (resReq, error) {
	var free resReq
	for _, n := range others {
		cpu, mem := capacity.ParseCPU(n.Status.Allocatable["cpu"]), capacity.ParseMem(n.Status.Allocatable["memory"])
		if cpu == nil || mem == nil {
			return free, &mcpserver.ValidationError{Msg: fmt.Sprintf("cannot read node `%s`'s allocatable resources — cannot check where `%s`'s pods would fit, so it is not drained", n.Metadata.Name, node)}
		}
		var used resReq
		for _, p := range pods {
			if p.Spec.NodeName == n.Metadata.Name && !p.isFinished() {
				used = used.add(podRequests(p))
			}
		}
		free = free.add(resReq{math.Max(0, *cpu-used.cpu), math.Max(0, *mem-used.mem)})
	}
	return free, nil
}

// planDrain is every refusal a drain makes before it cordons. The capacity check is necessary,
// not sufficient: a sum over nodes, not a bin-packing, so nodeSelectors, affinity and per-node
// fragmentation can still leave a pod Pending when it passes. It catches the drain that cannot
// possibly fit.
func planDrain(pods []podObj, pvs []pvObj, node string, others []nodeObj) (drainPlan, error) {
	plan := classify(pods, node, pvs, others)
	for _, p := range plan.toEvict {
		plan.moving = plan.moving.add(podRequests(p))
	}
	free, err := freeRoom(pods, node, others)
	if err != nil {
		return plan, err
	}
	plan.free = free
	if plan.moving.mem > free.mem || plan.moving.cpu > free.cpu {
		return plan, &mcpserver.ValidationError{Msg: fmt.Sprintf(
			"draining `%s` would move %d pod(s) requesting %s memory / %s CPU, but the other schedulable nodes have only %s / %s free — they would sit Pending. Nothing was changed.",
			node, len(plan.toEvict), fmtMem(plan.moving.mem), fmtCPU(plan.moving.cpu), fmtMem(free.mem), fmtCPU(free.cpu))}
	}
	return plan, nil
}
