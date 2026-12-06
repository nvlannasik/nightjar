package capacity

import (
	"sort"
	"time"
	"unicode/utf16"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

const (
	maxPods    = 40
	maxEvicted = 15
)

type podContainer struct {
	Resources resources `json:"resources"`
}

type containerStatus struct {
	Ready        bool `json:"ready"`
	RestartCount int  `json:"restartCount"`
}

type podCondition struct {
	Type               string `json:"type"`
	LastTransitionTime string `json:"lastTransitionTime"`
}

// podLike is the part of a Pod this tool reads.
type podLike struct {
	Metadata podMeta `json:"metadata"`
	Spec     struct {
		Containers []podContainer `json:"containers"`
	} `json:"spec"`
	Status struct {
		Phase             string            `json:"phase"`
		QOSClass          string            `json:"qosClass"`
		Reason            string            `json:"reason"`
		Message           string            `json:"message"`
		Conditions        []podCondition    `json:"conditions"`
		ContainerStatuses []containerStatus `json:"containerStatuses"`
	} `json:"status"`
}

type nodeInfo struct {
	name        string
	allocatable map[string]string
}

// nodeUsage is what Prometheus said; nil is "no answer", never zero.
type nodeUsage struct {
	memoryAvailable, memoryTotal, rootFsAvailable, rootFsSize *float64
	podWorkingSet                                             map[string]float64 // "namespace/pod"
	unavailable                                               []string
}

type evictedPod struct {
	Namespace string  `json:"namespace"`
	Pod       string  `json:"pod"`
	QOS       string  `json:"qos,omitempty"`
	At        *string `json:"at"`
	Message   string  `json:"message"`
}

// isoOf is the instant as toISOString prints it; null when it does not parse.
func isoOf(s string) *string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil
	}
	iso := mcpserver.ISOFromMillis(float64(t.UnixMilli()))
	return &iso
}

// utf16Prefix is `s.slice(0, n)`: n UTF-16 code units, as JavaScript counts them.
func utf16Prefix(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:n])) // shortcut: a cut inside a surrogate pair prints U+FFFD; kubelet messages are ASCII
}

// evictedOf: the pods the kubelet evicted from this node, newest first, with its own message
// (resource, threshold, what the pod was using against its request). They are phase Failed, which
// the live pod list leaves out, so they had nowhere to appear (master3-vm, 2026-11-14).
func evictedOf(pods []podLike) []evictedPod {
	out := []evictedPod{}
	for _, p := range pods {
		if p.Status.Phase != "Failed" || p.Status.Reason != "Evicted" {
			continue
		}
		var at *string
		for _, c := range p.Status.Conditions {
			if c.Type == "DisruptionTarget" {
				at = isoOf(c.LastTransitionTime)
				break
			}
		}
		out = append(out, evictedPod{Namespace: p.Metadata.Namespace, Pod: p.Metadata.Name, QOS: p.Status.QOSClass,
			At: at, Message: utf16Prefix(p.Status.Message, 300)})
	}
	// String(at ?? "").localeCompare: ISO strings of one shape, so byte order is instant order.
	sort.SliceStable(out, func(i, j int) bool { return deref(out[i].At) > deref(out[j].At) })
	return out[:min(len(out), maxEvicted)]
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
