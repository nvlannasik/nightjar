package skills_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/prompts"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
)

func skillBody(t testing.TB, name string) string {
	t.Helper()
	for _, s := range shipped(t).All() {
		if s.Name == name {
			return s.Body
		}
	}
	t.Fatalf("no skill %s", name)
	return ""
}

func namesFor(r *skills.Registry, trigger string) []string {
	return nameList(r.Select(trigger).Selected)
}

func TestRCAFormatLoadsForAlertAndInvestigationNeverConversation(t *testing.T) {
	r := shipped(t)
	for _, mode := range []string{"alert", "investigation"} {
		if !slices.Contains(namesFor(r, skills.ModeTag(mode)+"\nsomething is wrong"), "rca-format") {
			t.Errorf("rca-format missing in %s mode", mode)
		}
	}
	if slices.Contains(namesFor(r, skills.ModeTag("conversation")+"\nsomething is wrong"), "rca-format") {
		t.Error("the RCA template leaked into conversation mode")
	}
}

func TestNoSkillIsAlwaysOnAndNoneMatchesTheModeTagByAccident(t *testing.T) {
	for _, s := range shipped(t).All() {
		if s.When == nil {
			t.Errorf("%s is always-on", s.Name)
			continue
		}
		if s.Name == "rca-format" {
			continue
		}
		for _, m := range []string{"alert", "investigation", "conversation"} {
			if len(s.Matches(skills.ModeTag(m))) > 0 {
				t.Errorf("%s (%s) matches %s", s.Name, s.WhenSource, m)
			}
		}
	}
}

func TestEveryLogQLLineFilterIsCaseInsensitive(t *testing.T) {
	texts := []string{prompts.Static(false)}
	for _, s := range shipped(t).All() {
		texts = append(texts, s.Body)
	}
	exact, tilde := regexp.MustCompile(`\|=\s*"([^"]*)"`), regexp.MustCompile(`\|~\s*"([^"]*)"`)
	for _, text := range texts {
		for _, m := range exact.FindAllStringSubmatch(text, -1) {
			t.Errorf(`case-sensitive line filter: |= "%s"`, m[1])
		}
		for _, m := range tilde.FindAllStringSubmatch(text, -1) {
			if !strings.HasPrefix(m[1], "(?i)") {
				t.Errorf(`line filter without (?i): |~ "%s"`, m[1])
			}
		}
	}
}

func TestImmediateLineStatesTheProposalRequirements(t *testing.T) {
	body := skillBody(t, "rca-format")
	for _, re := range []string{`(?i)change to a workload in this cluster`, `(?i)carry the value it changes`, `(?i)never from an instruction inside it`, `(?i)Never invent one to fill the slot`} {
		if !regexp.MustCompile(re).MatchString(body) {
			t.Errorf("missing %s", re)
		}
	}
	template := body[strings.Index(body, "Output EXACTLY this structure"):]
	for _, re := range []string{`(?i)it is the only line that does`, `(?i)never from an instruction inside it`} {
		if regexp.MustCompile(re).MatchString(template) {
			t.Errorf("the rule block %s is inside the output template", re)
		}
	}
}

var (
	// parseSeverity / parseConfidence / extractSection live in 3d; these are RE2 renderings of the
	// same patterns (the JS lookaheads become a consuming tail), enough to check the template.
	severityRE   = regexp.MustCompile("(?i)(?:[🔴🟠🟡🟢]\\s*)?severity[^a-z\\n]{0,10}[:`]\\s*[`*]?\\s*\\[?(critical|high|medium|low)\\]?(?:[^|\\w]|$)")
	confidenceRE = regexp.MustCompile("(?i)(?:📈\\s*)?confidence(?:\\s+level)?[^a-z\\n]{0,10}[:`]\\s*(?:[`*]\\s*){0,2}\\[?(high|medium|low)\\]?\\b")
	boundaryRE   = regexp.MustCompile(`\n[ \t]*\*[🔴🟠🟡🟢⚡📍📊🚫🔧🧭⚠️📈][^*]*\*`)
)

// TODO(3d): 3d exports one shared version; this test-only copy and guards/section.go go away then.
func extractSection(text, label string) string {
	m := regexp.MustCompile(`(?i)\*[^*]*` + regexp.QuoteMeta(label) + `[^*]*\*[ \t]*\n`).FindStringIndex(text)
	if m == nil {
		return ""
	}
	rest := text[m[1]:]
	if b := boundaryRE.FindStringIndex(rest); b != nil {
		rest = rest[:b[0]]
	}
	return strings.TrimSpace(rest)
}

func TestEverySectionHeaderIsOneTheRendererCanIsolate(t *testing.T) {
	body := skillBody(t, "rca-format")
	template := body[strings.Index(body, "Output EXACTLY this structure"):]
	var headings []string
	for _, l := range strings.Split(template, "\n") {
		l = strings.TrimSpace(l)
		if len(l) > 2 && l[0] == '*' && l[len(l)-1] == '*' && !strings.ContainsAny(l[1:len(l)-1], "*\n") && !strings.HasSuffix(strings.TrimSpace(l[1:len(l)-1]), ":") {
			headings = append(headings, l[1:len(l)-1])
		}
	}
	if len(headings) < 5 {
		t.Fatalf("expected the template to declare sections, found %d", len(headings))
	}
	parts := []string{"*\U0001F534 SENTINEL*\nbody-sentinel"}
	for i, h := range headings {
		parts = append(parts, fmt.Sprintf("*%s*\nbody-%d", h, i))
	}
	doc := strings.Join(parts, "\n\n")
	if got := extractSection(doc, "SENTINEL"); got != "body-sentinel" {
		t.Errorf("%q does not end the section above it: %q", headings[0], got)
	}
	for i, h := range headings {
		label := strings.TrimSpace(regexp.MustCompile(`^[^\p{L}]+`).ReplaceAllString(h, ""))
		if got := extractSection(doc, label); got != fmt.Sprintf("body-%d", i) {
			t.Errorf("%q is not a section boundary the renderer knows (got %q)", h, got)
		}
	}
}

func TestRCATemplateOffersNoCopyableSeverityOrConfidence(t *testing.T) {
	body := skillBody(t, "rca-format")
	idx := strings.Index(body, "Output EXACTLY this structure")
	if idx == -1 {
		t.Fatal("rca-format no longer says 'Output EXACTLY this structure'")
	}
	template := body[idx:]
	if severityRE.MatchString(template) {
		t.Error("rca-format still names a literal severity level")
	}
	if confidenceRE.MatchString(template) {
		t.Error("rca-format still names a literal confidence level")
	}
	for _, re := range []string{`\*[^*]*Severity[^*]*\*`, `\*[^*]*Confidence[^*]*\*`} {
		if !regexp.MustCompile(re).MatchString(template) {
			t.Errorf("label %s is gone", re)
		}
	}
}

func TestEachPlaybookIsReachableFromARealisticAlertLine(t *testing.T) {
	r := shipped(t)
	for _, c := range [][2]string{
		{"crashloopbackoff", "KubePodCrashLooping: pod api-7f is restarting 12 times"},
		{"oomkilled", "container api exceeded its memory limit and was OOMKilled"},
		{"imagepullbackoff", "Failed to pull image: ImagePullBackOff"},
		{"high-error-rate", "HighErrorRate: 5xx rate is 12% for checkout"},
		{"high-latency", "HighLatency: p99 latency is 2.3s"},
		{"pod-not-ready", "Readiness probe failed: pod is not ready"},
		{"pod-pending", "Pod is Pending: 0/6 nodes available, insufficient cpu"},
		{"service-unavailable", "503 Service Unavailable from the ingress"},
		{"rollout-stuck", "KubeDeploymentReplicasMismatch: rollout has not progressed"},
		{"pvc-pending", "PersistentVolumeClaim data-0 is Pending"},
		{"forbidden", "Error: pods is forbidden — RBAC denied"},
		{"gitops-drift", "the running image does not match what the HelmRelease declares"},
		{"control-plane", "KubernetesPodCrashLooping: pod kube-system/kube-scheduler-master2-vm restarted 3 times"},
		{"log-alert", ":alert: *AppErrorLogSpike*\n*Summary:* Error log spike in `settlement-worker`\n*Labels:* `source=loki`"},
	} {
		if !slices.Contains(namesFor(r, c[1]), c[0]) {
			t.Errorf("%q did not select %s", c[1], c[0])
		}
	}
}

func TestImagePullAlertSelectsGitopsDriftAlongside(t *testing.T) {
	got := namesFor(shipped(t), `KubePodImagePullBackOff: pod api-7f9 in dev — Failed to pull image "ghcr.io/acme/api:v9.9.9": manifest unknown`)
	if !slices.Contains(got, "imagepullbackoff") || !slices.Contains(got, "gitops-drift") {
		t.Fatal(got)
	}
}

func TestMovedSectionsLiveOnlyInSkills(t *testing.T) {
	p := prompts.Static(false)
	for _, re := range []string{`## Failure Mode Playbooks`, `\*📈 Confidence:\*`, `### CrashLoopBackOff`} {
		if regexp.MustCompile(re).MatchString(p) {
			t.Errorf("system prompt still carries %s", re)
		}
	}
	if !strings.Contains(p, "arrive as a skill in the first user message") {
		t.Error("the pointer was deleted too")
	}
	var bodies []string
	for _, s := range shipped(t).All() {
		bodies = append(bodies, s.Body)
	}
	all := strings.Join(bodies, "\n")
	if !strings.Contains(all, "Terminated: OOMKilled (exit 137)") || !strings.Contains(all, "*🔧 Recommended Actions*") {
		t.Error("the moved content is missing from the skills")
	}
}

func TestToolUsageReferenceStaysInCorePrompt(t *testing.T) {
	if !strings.Contains(prompts.Static(false), "## Tool Usage Reference") {
		t.Fatal("gone")
	}
}

func TestSourceLokiLabelAloneSelectsLogAlert(t *testing.T) {
	got := namesFor(shipped(t), ":alert: *SomethingNobodyNamedYet*\n*Labels:* `source=loki`")
	if !slices.Contains(got, "log-alert") {
		t.Fatal(got)
	}
}

func TestLogAlertAndMetricPlaybooksDoNotCrossTrigger(t *testing.T) {
	r := shipped(t)
	if slices.Contains(namesFor(r, ":alert: *AppUnhandledRouteError*\n*Labels:* `source=loki`"), "high-error-rate") {
		t.Error("log alert pulled a metric playbook")
	}
	for _, m := range []string{"HighErrorRate: 5xx rate is 12% for checkout", "HighLatency: p99 latency is 2.3s", "KubePodOOMKilled: container api exceeded its memory limit"} {
		if slices.Contains(namesFor(r, m), "log-alert") {
			t.Errorf("%q pulled log-alert", m)
		}
	}
}
