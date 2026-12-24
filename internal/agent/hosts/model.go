// Package hosts is the Hosts page's model: every machine a devops-vm-agent reports, with, for a Kubernetes
// node, the live half read over MCP (TS dashboard/nodes.ts and the history figures of node-views.ts). The
// json tags are TS's own, so a golden file made by the TS code compares key for key.
package hosts

import (
	"cmp"
	"slices"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
)

// Tone is how loud a figure is; "" says nothing.
type Tone string

// The tones.
const (
	ToneNone     Tone = ""
	ToneOK       Tone = "ok"
	ToneWarning  Tone = "warning"
	ToneCritical Tone = "critical"
)

var toneRank = map[Tone]int{ToneCritical: 0, ToneWarning: 1, ToneOK: 2, ToneNone: 3}

// BudgetPart is one segment of a control plane's memory budget, bottom (pods) to top (available).
type BudgetPart struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Mi    int    `json:"mi"`
}

// Flag is what on a card deserves a look.
type Flag struct {
	Text string `json:"text"`
	Tone Tone   `json:"tone"`
}

// K8s is a node as Kubernetes lists it.
type K8s struct {
	Ready    *string  `json:"ready"`
	Pressure []string `json:"pressure"`
	Cordoned bool     `json:"cordoned"`
	Taints   []string `json:"taints"`
}

// Pods is the pods' working set against allocatable: the kubelet's pod-allocatable MemoryPressure signal.
type Pods struct {
	Count         int  `json:"count"`
	WorkingSetMi  int  `json:"workingSetMi"`
	AllocatableMi int  `json:"allocatableMi"`
	HeadroomMi    int  `json:"headroomMi"`
	Tone          Tone `json:"tone"`
}

// Agent is the host's devops-vm-agent.
type Agent struct {
	Version         *string  `json:"version"`
	LastSeenSeconds int      `json:"lastSeenSeconds"`
	Units           []string `json:"units"`
}

// Disk is the root disk.
type Disk struct {
	TotalGi     float64 `json:"totalGi"`
	AvailableGi float64 `json:"availableGi"`
	UsedPct     int     `json:"usedPct"`
	Tone        Tone    `json:"tone"`
}

// Service is a systemd unit's memory.
type Service struct {
	Unit string `json:"unit"`
	Mi   int    `json:"mi"`
}

// Process is one of the largest processes by RSS; Where is "pod", its unit, or "—".
type Process struct {
	Name  string `json:"name"`
	PID   int    `json:"pid"`
	Mi    int    `json:"mi"`
	Where string `json:"where"`
}

// Machine is what the snapshot says about the host itself, outside the pods.
type Machine struct {
	AgeSeconds  int       `json:"ageSeconds"`
	Stale       bool      `json:"stale"`
	TotalMi     int       `json:"totalMi"`
	AvailableMi int       `json:"availableMi"`
	AnonMi      int       `json:"anonMi"`
	CacheMi     int       `json:"cacheMi"`
	Swap        string    `json:"swap"`
	AllPodsMi   *int      `json:"allPodsMi"`
	Load        []float64 `json:"load"`
	UptimeHours *float64  `json:"uptimeHours"`
	Disk        *Disk     `json:"disk"`
	Services    []Service `json:"services"`
	Processes   []Process `json:"processes"`
}

// Budget is a control plane's whole memory as one budget.
type Budget struct {
	Parts         []BudgetPart `json:"parts"`
	TotalMi       int          `json:"totalMi"`
	AllocatableMi int          `json:"allocatableMi"`
}

// Card is one host or node. ID is the agent's name for the host when one reports, else the node name; Name
// is the node name (or the host's name for a standalone one); Cluster nil is standalone.
type Card struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Cluster      *string         `json:"cluster"`
	Roles        []string        `json:"roles"`
	ControlPlane bool            `json:"controlPlane"`
	Holds        []string        `json:"holds"`
	K8s          *K8s            `json:"k8s"`
	Pods         *Pods           `json:"pods"`
	Agent        *Agent          `json:"agent"`
	Host         *Machine        `json:"host"`
	Budget       *Budget         `json:"budget"`
	LastAction   *vm.VMActionRow `json:"lastAction"`
	Flags        []Flag          `json:"flags"`
	Lowest7d     []*int          `json:"-"` // not in the TS-shaped JSON; WeekBuckets values in Mi, nil where nothing was reported; empty without points
}

// Holder is a leader Lease and the node holding it.
type Holder struct {
	Label string `json:"label"`
	Node  string `json:"node"`
}

// Group is one cluster's cards. Note says why the Kubernetes half is missing, when it is.
type Group struct {
	Name      string   `json:"name"`
	Reachable bool     `json:"reachable"`
	Note      *string  `json:"note"`
	Holders   []Holder `json:"holders"`
	Cards     []Card   `json:"cards"`
}

// Summary counts the page's headline figures.
type Summary struct {
	Hosts       int      `json:"hosts"`
	Clusters    int      `json:"clusters"`
	Standalone  int      `json:"standalone"`
	NeedLook    []string `json:"needLook"`
	Unreachable []string `json:"unreachable"`
	Reporting   int      `json:"reporting"`
}

// Model is everything the three hosts operations show.
type Model struct {
	Clusters    []Group          `json:"clusters"`
	Standalone  []Card           `json:"standalone"`
	Actions     []vm.VMActionRow `json:"actions"`
	Unavailable []string         `json:"unavailable"`
	Summary     Summary          `json:"summary"`
}

func worstTone(c Card) Tone {
	if len(c.Flags) == 0 {
		return ToneNone
	}
	return c.Flags[0].Tone
}

func needsLook(c Card) bool {
	return slices.ContainsFunc(c.Flags, func(f Flag) bool { return f.Tone == ToneWarning || f.Tone == ToneCritical })
}

// sortCards is TS byAttention: worst flag, control planes first, then the name as JS localeCompare orders it,
// which is the CLDR root collation, not bytes: "a_b" before "a-b" before "a1", "e" before "E" before "é".
func sortCards(cards []Card) {
	col := collate.New(language.Und)
	slices.SortStableFunc(cards, func(a, b Card) int {
		if c := cmp.Compare(toneRank[worstTone(a)], toneRank[worstTone(b)]); c != 0 {
			return c
		}
		if a.ControlPlane != b.ControlPlane {
			if a.ControlPlane {
				return -1
			}
			return 1
		}
		return col.CompareString(a.Name, b.Name)
	})
}
