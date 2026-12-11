package gates

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Kinds are the workload kinds a proposal may name, in the order TS iterates LISTING_FOR_KIND.
var Kinds = []string{"deployment", "statefulset", "daemonset"}

// ListingForKind is the listing tool that holds the current spec for each kind.
var ListingForKind = map[string]string{
	"deployment":  "k8s_list_deployments",
	"statefulset": "k8s_list_statefulsets",
	"daemonset":   "k8s_list_daemonsets",
}

// WorkloadActions address a workload by kind + name; the MCP server defaults the kind to deployment.
var WorkloadActions = map[string]bool{"k8s_rollout_restart": true, "k8s_set_image": true, "k8s_set_resources": true, "k8s_scale": true}

var kindLabel = map[string]string{"deployment": "Deployment", "statefulset": "StatefulSet", "daemonset": "DaemonSet"}

// workloadItems is a listing tool's items, ok=false when the payload is not a readable list.
func workloadItems(listing string) ([]any, bool) {
	start, end := strings.Index(listing, "["), strings.LastIndex(listing, "]")
	if start < 0 || end <= start {
		return nil, false
	}
	var v any
	if json.Unmarshal([]byte(listing[start:end+1]), &v) != nil {
		return nil, false
	}
	items, ok := v.([]any)
	return items, ok
}

// HoldsWorkload is whether this listing holds a workload of that name; known=false when it is unreadable.
func HoldsWorkload(listing, name string) (holds, known bool) {
	items, ok := workloadItems(listing)
	if !ok {
		return false, false
	}
	for _, w := range items {
		if m := obj(w); m != nil && m["name"] == name {
			return true, true
		}
	}
	return false, true
}

// WrongKindRefusal refuses a workload proposed under a kind it is not (bench B04), or one that no
// kind holds once every listing was read (bench C12, 2026-11-14). `listings` maps kind to that
// kind's listing output; an absent key is a listing that was not read.
func WrongKindRefusal(action string, params map[string]any, listings map[string]string) string {
	if !WorkloadActions[action] {
		return ""
	}
	name, ns, kind := str(params, "name"), str(params, "namespace"), "deployment"
	if _, ok := params["kind"].(string); ok {
		kind = str(params, "kind")
	}
	if _, known := ListingForKind[kind]; name == "" || !known {
		return ""
	}
	// has: nil when the listing is absent or unreadable
	has := func(k string) *bool {
		l, ok := listings[k]
		if !ok {
			return nil
		}
		holds, known := HoldsWorkload(l, name)
		if !known {
			return nil
		}
		return &holds
	}
	if h := has(kind); h == nil || *h {
		return ""
	}
	var actual []string
	for _, k := range Kinds {
		if h := has(k); k != kind && h != nil && *h {
			actual = append(actual, k)
		}
	}
	if len(actual) == 0 {
		return noKindHolds(name, ns, listings, has)
	}
	is := make([]string, len(actual))
	for i, k := range actual {
		is[i] = kindLabel[k]
	}
	return fmt.Sprintf("`%s/%s` is a %s, not a %s — no %s of that name exists in `%s`, so this card would act on "+
		"nothing, or on another workload that shares the name. If the change is right, propose it again with kind: %s.",
		ns, name, strings.Join(is, " and a "), kindLabel[kind], kindLabel[kind], ns, actual[0])
}

// noKindHolds is the refusal for a name no kind holds. Provable only when every listing was read.
func noKindHolds(name, ns string, listings map[string]string, has func(string) *bool) string {
	for _, k := range Kinds {
		if h := has(k); h == nil || *h {
			return ""
		}
	}
	var near []string
	for _, k := range Kinds {
		items, _ := workloadItems(listings[k])
		for _, w := range items {
			n := ""
			if m := obj(w); m != nil && m["name"] != nil {
				n = jsString(m["name"])
			}
			if n != "" && (strings.Contains(n, name) || strings.Contains(name, n)) {
				near = append(near, fmt.Sprintf("%s `%s`", kindLabel[k], n))
			}
		}
	}
	out := fmt.Sprintf("there is no Deployment, StatefulSet or DaemonSet named `%s` in `%s`, so this card would act on nothing.", name, ns)
	if len(near) > 0 {
		out += " Close names there: " + strings.Join(near[:min(5, len(near))], ", ") + "."
	}
	return out + " Name the workload exactly as the listing does."
}
