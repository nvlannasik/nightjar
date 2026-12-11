package gates

import (
	"fmt"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/quantity"
)

// CanonicalImage is an image reference the way the container runtime resolves it, for comparing two
// of them: Docker Hub's implicit registry (docker.io, also index.docker.io / registry-1.docker.io),
// its implicit `library/` namespace and the implicit `:latest`. A first segment with a `.` or `:`,
// or `localhost`, is a registry. This is NOT gitops.ParseImage, which targets the registry API
// host and drops a digest's repository form; the two answer different questions.
func CanonicalImage(ref string) string {
	rest := jsstr.Trim(ref)
	digest := ""
	if at := strings.Index(rest, "@"); at >= 0 {
		digest, rest = rest[at:], rest[:at]
	}
	if digest == "" && strings.LastIndex(rest, ":") <= strings.LastIndex(rest, "/") {
		rest += ":latest"
	}
	first, _, _ := strings.Cut(rest, "/")
	hasRegistry := strings.Contains(rest, "/") && (strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost")
	registry, path := "docker.io", rest
	if hasRegistry {
		registry, path = jsLower(first), rest[len(first)+1:]
	}
	if registry == "index.docker.io" || registry == "registry-1.docker.io" {
		registry = "docker.io"
	}
	if registry == "docker.io" && !strings.Contains(path, "/") {
		path = "library/" + path
	}
	return registry + "/" + path + digest
}

// jsLower is JS toLowerCase where it differs from Go's: U+0130 lowers to "i" + U+0307. (The final-sigma
// context rule is not ported; a registry host with a capital sigma is not a thing.)
func jsLower(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "\u0130", "i\u0307"))
}

// NoOpImageRefusal refuses a k8s_set_image that writes back the image already running (bench C03).
// Tolerant like parsePods: the payload is another repo's output, anything unreadable refuses nothing.
func NoOpImageRefusal(action string, params map[string]any, listing string) string {
	if action != "k8s_set_image" {
		return ""
	}
	workload, proposed, container := str(params, "name"), str(params, "image"), str(params, "container")
	if workload == "" || proposed == "" {
		return ""
	}
	items, ok := workloadItems(listing)
	if !ok {
		return ""
	}
	var containers []any
	for _, w := range items {
		if m := obj(w); m != nil && m["name"] == workload {
			containers, _ = m["containers"].([]any)
			break
		}
	}
	if len(containers) == 0 {
		return ""
	}
	// With a container named, only that one counts. Without, or with a name no container has (the
	// model invents one: A13), any container already on this image makes the write a no-op.
	var named []any
	for _, c := range containers {
		if m := obj(c); m != nil && m["name"] == container {
			named = append(named, c)
		}
	}
	relevant := containers
	if len(named) > 0 {
		relevant = named
	}
	want := CanonicalImage(proposed)
	for _, c := range relevant {
		if img, ok := obj(c)["image"].(string); ok && CanonicalImage(img) == want {
			return fmt.Sprintf("the image being proposed is the image `%s` is already running (`%s`), so this "+
				"card would write the spec back to what it already says and change nothing. A rollout would restart "+
				"the pods and they would come up on the same image, against the same fault. If the image really is "+
				"the problem, the fix names a DIFFERENT tag — the one that was running before, or one the evidence "+
				"shows works. If it is not the problem, say what is, or that the cause could not be determined.", workload, proposed)
		}
	}
	return ""
}

// resourceFields maps a proposal field to the key k8s_recommend_resources reports its configured value under.
var resourceFields = [][2]string{
	{"cpu_request", "cpuRequest"}, {"memory_request", "memoryRequest"}, {"cpu_limit", "cpuLimit"}, {"memory_limit", "memoryLimit"},
}

// matchRows is every row of this workload (and container, when named).
func matchRows(rows []any, workload, container string) []map[string]any {
	var out []map[string]any
	for _, r := range rows {
		if m := obj(r); m != nil && m["workload"] == workload && (container == "" || m["container"] == container) {
			out = append(out, m)
		}
	}
	return out
}

// NoOpResourcesRefusal refuses a k8s_set_resources that proposes the values already configured
// (bench A05). Compared as quantities: 1000m is 1, 64 is not 64m.
func NoOpResourcesRefusal(action string, params map[string]any, recommendations string) string {
	if action != "k8s_set_resources" {
		return ""
	}
	workload, container := str(params, "name"), str(params, "container")
	if workload == "" {
		return ""
	}
	items, ok := RecommendationRows(recommendations)
	if !ok {
		return ""
	}
	rows := matchRows(items, workload, container)
	if len(rows) == 0 {
		return ""
	}
	var same []string
	for _, f := range resourceFields {
		proposed, _ := params[f[0]].(string)
		if proposed == "" {
			continue
		}
		configured, found := "", false
		for _, r := range rows {
			if s, ok := obj(r["current"])[f[1]].(string); ok {
				configured, found = s, true
				break
			}
		}
		if !found {
			return "" // nothing to compare against: say nothing
		}
		a, aok := quantity.Parse(proposed)
		b, bok := quantity.Parse(configured)
		if !aok || !bok || a != b {
			return "" // a real change, or unreadable
		}
		same = append(same, f[0]+"="+proposed)
	}
	if len(same) == 0 {
		return ""
	}
	return fmt.Sprintf("every value in this proposal is the value `%s` is already configured with "+
		"(%s), so the card would write the spec back to what it already says. If the "+
		"current size is the fault — a limit too low to run under, a request too large to schedule — the "+
		"fix names a DIFFERENT number, and `k8s_recommend_resources` is where that number comes from. "+
		"If the size is not the fault, say what is.", workload, strings.Join(same, ", "))
}
