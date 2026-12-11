package gates

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// jsDot is a JS `.`: not a line terminator (\n, \r, U+2028, U+2029).
const jsDot = `[^\n\r\x{2028}\x{2029}]`

// A FailedScheduling message always opens with "0/3 nodes are available:", whatever the reason, so that
// phrase is NOT a resource fault (A07); the reason a resize fixes is `insufficient cpu|memory`.
var resourceFault = regexp.MustCompile(jsstr.CaseFoldASCII(
	`\b(oomkill\w*|out of memory|exit code 137|memory limit|memory pressure|cpu pressure|throttl\w*|insufficient (?:cpu|memory)|evicted|didn'?t have free ports|over` +
		jsDot + `?provision\w*|under` + jsDot + `?provision\w*|no_requests|oom_risk|cpu_throttled)\b`))

// ephemeral is eviction for the pod's OWN ephemeral-storage limit, which k8s_set_resources cannot change (bench C13).
var ephemeral = regexp.MustCompile(jsstr.CaseFoldASCII(`ephemeral[- ]?storage|ephemeral local storage|local storage usage|local ephemeral storage`))

var cpuOrMemoryFault = regexp.MustCompile(jsstr.CaseFoldASCII(
	`\b(oomkill\w*|out of memory|exit code 137|memory limit|memory pressure|cpu pressure|throttl\w*|insufficient (?:cpu|memory)|cpu_throttled|oom_risk)\b`))

// ResourceFaultRefusal: resizing needs a fault that resizing addresses, read from the cluster. Fault
// lines are scoped to the target's own name (remediation 112 resized cloudflared on another pod's
// OOMKill). Fails open with no thread to read. Skipped for a human's own request by the caller.
func ResourceFaultRefusal(p Proposal, observed *string) string {
	if p.Action != "k8s_set_resources" {
		return ""
	}
	storage := fmt.Sprintf("resizing `%s/%s` is refused: the eviction is for its ephemeral-storage limit, "+
		"and this action changes cpu and memory only — the pod would be evicted again for the same reason. No "+
		"whitelisted action raises an ephemeral-storage limit; say what the limit is and what the container writes, and "+
		"that the change belongs in its manifest.", p.Namespace, p.Name)
	if ephemeral.MatchString(u16(p.Reason)) {
		return storage
	}
	if observed == nil {
		return ""
	}
	name := jsLower(p.Name)
	var fault []string
	for _, line := range strings.Split(*observed, "\n") {
		if strings.Contains(jsLower(line), name) && resourceFault.MatchString(u16(line)) {
			fault = append(fault, line)
		}
	}
	if len(fault) > 0 && allStr(fault, func(l string) bool { return ephemeral.MatchString(l) && !cpuOrMemoryFault.MatchString(l) }) {
		return storage
	}
	if len(fault) > 0 {
		return ""
	}
	return fmt.Sprintf("resizing `%s/%s` is refused: nothing this investigation read "+
		"shows a fault that a different request or limit would address — no OOMKill, no throttling, no "+
		"scheduling pressure. A container that crashes on its config, a wrong connection string and an "+
		"unreadable log all survive a resize unchanged. Name the fault you did find, or say it could not "+
		"be determined.", p.Namespace, p.Name)
}

func allStr(xs []string, f func(string) bool) bool {
	for _, x := range xs {
		if !f(x) {
			return false
		}
	}
	return true
}

var saturation = regexp.MustCompile(jsstr.CaseFoldASCII(
	`\b(throttl\w*|saturat\w*|cpu limit|memory limit|backlog|queue depth|oldest_job|not draining|pending pods?|unschedulable|hpa|maxreplicas|resource pressure|capacity)\b`))

// ScaleOutRefusal: scaling OUT needs something in this thread to have measured the workload as
// saturated — its own name and a saturation word on one LINE (a character window is not proximity in
// tool output). Skipped for replicas 0 (the quarantine gate owns it) and for a human's own request.
func ScaleOutRefusal(p Proposal, observed *string) string {
	if p.Action != "k8s_scale" {
		return ""
	}
	v := p.ToolParams["replicas"]
	replicas, _ := numberOf(v)
	if !isNumber(v) || replicas == 0 {
		return ""
	}
	refusal := fmt.Sprintf("Scaling `%s/%s` to %s is refused: nothing in this investigation measures that workload as "+
		"saturated — no throttling, queue backlog or scheduling pressure of its own. Latency and 5xx look the "+
		"same when the fault is in a dependency or in configuration, and replicas copy that fault instead of "+
		"relieving it. Measure the workload first, or fix what it is waiting on.", p.Namespace, p.Name, jsstr.NumberString(replicas))
	if observed == nil {
		return refusal
	}
	name := jsLower(p.Name)
	for _, line := range strings.Split(*observed, "\n") {
		if strings.Contains(jsLower(line), name) && saturation.MatchString(line) {
			return ""
		}
	}
	return refusal
}

// isNumber is `typeof v === "number"` for a decoded value.
func isNumber(v any) bool {
	switch v.(type) {
	case float64, int:
		return true
	}
	return false
}

var (
	// bare drops the Docker Hub prefixes, anchored on a delimiter so `myregistry.com/library/foo` is untouched.
	// Order matters: the combined `docker.io/library/` has to go first.
	libraryPrefix = regexp.MustCompile(`(^|[` + jsstr.SpaceClass + "\"'`(=])(?:(?:index\\.)?docker\\.io/)?library/")
	hubPrefix     = regexp.MustCompile(`(^|[` + jsstr.SpaceClass + "\"'`(=])(?:index\\.)?docker\\.io/")
)

func bare(v string) string {
	return hubPrefix.ReplaceAllString(libraryPrefix.ReplaceAllString(v, "${1}"), "${1}")
}

// UnseenImageRefusal: an image change must name an image something in this thread showed — a tool
// result, or the person asking. Grounded when the full image appears in the evidence, or when the user
// named the TAG in words on a repository the cluster already runs. NOT skipped for a user request.
func UnseenImageRefusal(p Proposal, observed *string, userText string) string {
	if p.Action != "k8s_set_image" {
		return ""
	}
	image := paramOr(p, "image", "")
	if image == "" {
		return ""
	}
	seenIn := ""
	if observed != nil {
		seenIn = *observed
	}
	target := bare(image)
	if strings.Contains(bare(seenIn+"\n"+userText), target) {
		return ""
	}
	if colon := strings.LastIndex(target, ":"); colon > strings.LastIndex(target, "/") {
		repo, tag := target[:colon], regexp.QuoteMeta(target[colon+1:])
		if strings.Contains(bare(seenIn), repo) && regexp.MustCompile(`(?:^|[^A-Za-z0-9_.-])`+tag+`(?:$|[^A-Za-z0-9_.-])`).MatchString(userText) {
			return ""
		}
	}
	return fmt.Sprintf("Setting the image to `%s` is refused: no tool result in this thread shows that image and nobody "+
		"asked for it by name, so it was invented rather than found. Name the exact image, or find the last "+
		"good one in the workload's rollout history.", image)
}
