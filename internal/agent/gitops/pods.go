package gitops

import (
	"encoding/json"
	"strings"
)

// PodHealth is a workload's pods as k8s_list_pods reports them (TS verify.ts PodHealth).
type PodHealth struct {
	Total    int     `json:"total"`
	Ready    int     `json:"ready"`
	NotReady int     `json:"notReady"`
	Restarts float64 `json:"restarts"`
}

// SummarizePods counts the pods whose name starts with namePrefix ("" = all). Ready is the
// container-level truth: a CrashLoopBackOff pod reports phase Running with ready=false. ok=false
// is "could not read" and must stay distinct from a healthy zero. It lives here, not in
// remediation, because the preflight needs it and gitops must not import remediation: Task 10's
// verification imports this one.
func SummarizePods(raw, namePrefix string) (PodHealth, bool) {
	var list []any
	if json.Unmarshal([]byte(raw), &list) != nil {
		return PodHealth{}, false
	}
	var h PodHealth
	for _, e := range list {
		p, _ := e.(map[string]any)
		name, isStr := p["name"].(string)
		if !isStr || (namePrefix != "" && !strings.HasPrefix(name, namePrefix)) {
			continue
		}
		h.Total++
		if p["ready"] == true && p["status"] == "Running" {
			h.Ready++
		}
		if n, isNum := p["restarts"].(float64); isNum {
			h.Restarts += n
		}
	}
	h.NotReady = h.Total - h.Ready
	return h, true
}
