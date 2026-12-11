package gates

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// u16 spells every astral rune as two characters, so a regexp bound like {0,80} or a `.` counts what
// JS counts: UTF-16 units, each half of a surrogate pair being one.
func u16(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r > 0xFFFF }) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if r > 0xFFFF {
			b.WriteString("��")
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

const (
	space = "[" + jsstr.SpaceClass + "]"
	// notAWorkload: kinds that are never the workload a restart rebuilds, however they are spelled before the name.
	notAWorkload = "services?|svc|ingress(?:es)?|configmaps?|cm|secrets?|endpoints?|endpointslices?|serviceaccounts?|networkpolic(?:y|ies)|netpol|pvcs?|persistentvolumeclaims?|hpas?|horizontalpodautoscalers?"
)

// citationRE is `_tool_name_ `argument“ (rca-format): where the evidence came from, not a claim about
// what is broken — "_k8s_get_endpoints_ `bench-a10/api`" cites the Service.
var citationRE = regexp.MustCompile("_[a-zA-Z0-9_]+_" + space + "*`[^`\\n]*`")

// names reports whether text names `name` AS the fault: a Service, Ingress or ConfigMap of the same
// name does not count, and neither does a tool citation (bench A10). JS used lookarounds; here the
// neighbour is consumed and put back, which finds the same occurrences.
func names(text, name string) bool {
	if name == "" {
		return false
	}
	n := regexp.QuoteMeta(name)
	qualified := regexp.MustCompile(jsstr.CaseFoldASCII(`\b(?:` + notAWorkload + `)(?:` + space + "*[`'\"]?(?:[a-zA-Z0-9-]+/)?|[/=])" + n + `($|[^a-zA-Z0-9-])`))
	own := qualified.ReplaceAllString(citationRE.ReplaceAllString(text, " "), " ${1}")
	return regexp.MustCompile(jsstr.CaseFoldASCII(`(?:^|[^a-zA-Z0-9-])` + n + `(?:$|[^a-zA-Z0-9-])`)).MatchString(own)
}

// HealthyTargetRefusal is a restart (or pod delete) against a workload that is FINE: every target pod
// is serving, and neither the RCA's root cause nor the alert (`mentions`) names it as the fault
// (incident 207: a card to restart the agent itself over a healthy certificate). Fails open.
func HealthyTargetRefusal(action string, params map[string]any, pods []PodState, mentions string) string {
	switch action {
	case "k8s_rollout_restart":
		name := str(params, "name")
		mine := podsOf(pods, name)
		if name == "" || len(mine) == 0 || !allPods(mine, isServing) || names(mentions, name) {
			return ""
		}
		return fmt.Sprintf("all %d pod(s) of `%s` are ready with zero restarts, and neither the root cause nor "+
			"the alert names `%s` as the fault. A rolling restart of a healthy workload repairs nothing — "+
			"it only rolls pods that are serving. If `%s` really is wedged while reading ready, the root "+
			"cause has to say so and why; otherwise the action belongs on the workload the root cause names.", len(mine), name, name, name)
	case "k8s_delete_pod":
		pod := str(params, "pod")
		var target *PodState
		for i := range pods {
			if pods[i].Name == pod {
				target = &pods[i]
				break
			}
		}
		if target == nil || !isServing(*target) {
			return ""
		}
		// the pod, its ReplicaSet, or its workload — `web-6b747db7c9-a1b2c` -> `web-6b747db7c9` -> `web`
		parts := strings.Split(pod, "-")
		for _, c := range []string{pod, joinHead(parts, 1), joinHead(parts, 2)} {
			if names(mentions, c) {
				return ""
			}
		}
		return fmt.Sprintf("`%s` is ready with zero restarts, and neither the root cause nor the alert names it or its "+
			"workload as the fault. Deleting a healthy pod repairs nothing; if it is wedged while reading ready, "+
			"the root cause has to say so.", pod)
	}
	return ""
}

// joinHead is parts.slice(0, -drop).join("-").
func joinHead(parts []string, drop int) string {
	if len(parts) <= drop {
		return ""
	}
	return strings.Join(parts[:len(parts)-drop], "-")
}

// probeFault is a failing or misconfigured probe being blamed, within one sentence.
var probeFault = regexp.MustCompile(jsstr.CaseFoldASCII(
	`\b(?:probes?|health ?checks?)\b[^.\n]{0,80}\b(?:fail\w*|misconfigur\w*|wrong|incorrect|invalid|broken|refus\w*|gagal|salah)\b` +
		`|\b(?:fail\w*|misconfigur\w*|wrong|incorrect|invalid|broken|gagal|salah)\b[^.\n]{0,40}\b(?:probes?|health ?checks?)\b`))

// PassingProbeRefusal is a restart (or one pod's delete) argued from a failing probe, on pods that are
// passing it (bench C01): Ready means the readiness probe passes NOW, zero restarts means no liveness
// probe ever killed a container, and a probe in the spec is rebuilt unchanged anyway.
func PassingProbeRefusal(action string, params map[string]any, pods []PodState, claim string) string {
	podName := ""
	if action == "k8s_delete_pod" {
		podName = str(params, "pod")
	}
	if action != "k8s_rollout_restart" && podName == "" {
		return ""
	}
	name := podName
	if name == "" {
		name = str(params, "name")
	}
	var mine []PodState
	if podName != "" {
		for _, p := range pods {
			if p.Name == podName {
				mine = append(mine, p)
			}
		}
	} else {
		mine = podsOf(pods, name)
	}
	if name == "" || len(mine) == 0 || !allPods(mine, isServing) || !probeFault.MatchString(u16(claim)) {
		return ""
	}
	what, subject, it := "restart", fmt.Sprintf("all %d pod(s) of `%s` are", len(mine), name), "every one of them"
	if podName != "" {
		what, subject, it = "pod delete", fmt.Sprintf("pod `%s` is", podName), "it"
	}
	return fmt.Sprintf("the %s is argued from a failing or misconfigured probe, and %s "+
		"Ready with zero restarts — the readiness probe is passing on %s right now, and no "+
		"liveness probe has ever killed a container. A `Readiness probe failed` event from a pod's first "+
		"seconds is the container starting, not a fault. If a probe really were misconfigured it would be in "+
		"the spec, which a %s rebuilds unchanged. Nothing here needs a change; if `%s` is wedged "+
		"while passing its probes, say what shows that instead.", what, subject, it, what, name)
}

// RBACRestartRefusal is a restart proposed against an RBAC denial (bench A13): a replacement pod
// presents the same ServiceAccount and is denied the same way. Only a denial naming a ServiceAccount
// IN THE TARGET'S NAMESPACE counts. Quotes and backslashes go first: the line arrives escaped as many
// times as it was wrapped, so no width between the tokens is ever the right one.
func RBACRestartRefusal(action string, params map[string]any, observed string) string {
	ns := str(params, "namespace")
	if (action != "k8s_delete_pod" && action != "k8s_rollout_restart") || observed == "" || ns == "" {
		return ""
	}
	plain := strings.NewReplacer(`\`, "", `"`, "", "'", "").Replace(observed)
	re := regexp.MustCompile(jsstr.CaseFoldASCII(`system:serviceaccount:` + regexp.QuoteMeta(ns) + `:([a-zA-Z0-9.-]+)` + space +
		`+cannot (get|list|watch|create|update|patch|delete) resource` + space + `+([a-zA-Z0-9.-]+)`))
	d := re.FindStringSubmatch(plain)
	if d == nil {
		return ""
	}
	return fmt.Sprintf("the evidence is an RBAC denial — ServiceAccount `%s/%s` cannot %s "+
		"`%s`. The API server checks RBAC on every request, so a restarted pod presents the same "+
		"ServiceAccount and is denied the same way; a corrected Role applies to the running pod without one. "+
		"The fix is the Role or RoleBinding granting that verb, and it belongs in Git.", ns, d[1], d[2], d[3])
}
