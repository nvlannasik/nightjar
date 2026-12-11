package proposal

import (
	"regexp"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/prompts"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// The four-places rule, pinned for the first three: parser, prompt list, system prompt. (The MCP
// server is the fourth.)

func TestPromptOffersEveryParseableAction(t *testing.T) {
	prompt := BuildPrompt(map[string]string{}, "some RCA text")
	for _, a := range ProposableActions {
		if !strings.Contains(prompt, `"action":"`+a+`"`) {
			t.Errorf("the prompt never offers %s", a)
		}
	}
	offered := map[string]bool{}
	for _, m := range regexp.MustCompile(`"action":"([a-z0-9_]+)"`).FindAllStringSubmatch(prompt, -1) {
		offered[m[1]] = true
	}
	in := map[string]bool{}
	for _, a := range ProposableActions {
		in[a] = true
	}
	for a := range offered {
		if !in[a] {
			t.Errorf("the prompt offers %s, which Parse rejects", a)
		}
	}
	if len(offered) != len(ProposableActions) {
		t.Errorf("offered %d actions, want %d", len(offered), len(ProposableActions))
	}
}

func TestEveryListedActionParses(t *testing.T) {
	minimal := map[string]string{
		"k8s_rollout_restart": `"namespace":"a","workload":"b"`,
		"k8s_set_image":       `"namespace":"a","workload":"b","kind":"deployment","image":"r/i:1"`,
		"k8s_set_resources":   `"namespace":"a","workload":"b","kind":"deployment","memory_limit":"1Gi"`,
		"k8s_scale":           `"namespace":"a","workload":"b","kind":"deployment","replicas":2`,
		"k8s_delete_pod":      `"namespace":"a","pod":"b-123"`,
		"k8s_delete_orphan":   `"namespace":"a","name":"b","kind":"configmap"`,
		"k8s_rollout_undo":    `"namespace":"a","workload":"b","kind":"deployment","to_revision":1`,
		"k8s_cordon":          `"node":"worker1"`,
		"k8s_uncordon":        `"node":"worker1"`,
		"k8s_drain":           `"node":"worker1"`,
		"vm_restart_service":  `"host":"vm-a","unit":"nginx.service"`,
	}
	if len(minimal) != len(ProposableActions) {
		t.Fatalf("%d minimal payloads for %d actions", len(minimal), len(ProposableActions))
	}
	for _, a := range ProposableActions {
		p := Parse(`{"action":"` + a + `",` + minimal[a] + `}`)
		if p == nil || p.Action != a {
			t.Errorf("%s did not parse", a)
		}
		if !strings.Contains(RetryNotice(`{"action":"`+a+`"}`), "RETRY. Your previous answer named") {
			t.Errorf("%s has no retry-notice prose", a)
		}
	}
}

// What the system prompt calls each action, in words (a reader's terms, not tool names).
var systemNames = map[string]*regexp.Regexp{
	"k8s_rollout_restart": regexp.MustCompile(`(?i)rolling restart`),
	"k8s_set_image":       regexp.MustCompile(`(?i)image change`),
	"k8s_set_resources":   regexp.MustCompile(`(?i)requests/limits`),
	"k8s_scale":           regexp.MustCompile(`(?i)replica scaling`),
	"k8s_delete_pod":      regexp.MustCompile(`(?i)single-pod delete`),
	"k8s_delete_orphan":   regexp.MustCompile(`k8s_delete_orphan`),
	"k8s_rollout_undo":    regexp.MustCompile(`(?i)roll back a Deployment`),
	"k8s_cordon":          regexp.MustCompile(`(?i)cordon`),
	"k8s_uncordon":        regexp.MustCompile(`(?i)uncordon`),
	"k8s_drain":           regexp.MustCompile(`(?i)drain a node`),
	"vm_restart_service":  regexp.MustCompile(`(?i)systemd service on a registered VM`),
}

func TestSystemPromptNamesEveryProposableAction(t *testing.T) {
	text := prompts.Static(false)
	from := strings.Index(text, "\n## Execution & Remediation")
	if from < 0 {
		t.Fatal("the Execution & Remediation section is gone")
	}
	section := text[from:]
	if end := strings.Index(section[1:], "\n## "); end >= 0 {
		section = section[:end+1]
	}
	for _, a := range ProposableActions {
		re, ok := systemNames[a]
		if !ok {
			t.Fatalf("no system-prompt name for %s", a)
		}
		if !re.MatchString(section) {
			t.Errorf("%s is proposable but the system prompt never names it", a)
		}
	}
}

func TestParseKeepsRealShapes(t *testing.T) {
	p := Parse(`{"action":"k8s_scale","namespace":"payment","workload":"api","kind":"deployment","replicas":0}`)
	if p == nil || !p.Quarantine || p.ToolParams["quarantine"] != true || p.ToolParams["replicas"] != float64(0) {
		t.Fatalf("quarantine lost: %+v", p)
	}
	if Parse(`{"action":"k8s_scale","namespace":"a","workload":"b","kind":"daemonset","replicas":2}`) != nil {
		t.Fatal("a daemonset has no replicas")
	}
	r := Parse(`{"action":"k8s_rollout_restart","namespace":"Shop","workload":"Web","kind":"Deployment","reason":"  "}`)
	if r == nil || r.Namespace != "shop" || r.Name != "web" || r.ToolParams["kind"] != "deployment" || r.Reason != "proposed by the agent after RCA" {
		t.Fatalf("normalising: %+v", r)
	}
}

func TestCapMemoryNeverSplitsAPair(t *testing.T) {
	m := strings.Repeat("m", 1599) + "😀"
	if got := CapMemory(m); jsstr.Len16(got) != 1599 || strings.ContainsRune(got, 0xfffd) {
		t.Fatalf("cap = %d units", jsstr.Len16(got))
	}
}
