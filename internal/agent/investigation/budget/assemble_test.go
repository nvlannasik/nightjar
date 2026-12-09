package budget

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

var bud = Budget{ContextTokens: 200_000, ReserveTokens: 9_120}

const system = "You are a DevOps agent.\nRules follow."

func bodySkill(name, body string, always ...bool) *skills.Skill {
	s := skill(name, 0, always...)
	s.Body = body
	return s
}

// The prompt-cache regression: the system prompt must not vary with the selected skills.
func TestSystemPromptIdenticalAcrossSkills(t *testing.T) {
	h := []llm.Message{user("pod is crashlooping")}
	a := AssembleRequest(h, system, nil, nil, bud)
	b := AssembleRequest(h, system, nil, []*skills.Skill{bodySkill("rca-format", "use this shape"), bodySkill("oomkilled", "check the limit")}, bud)
	eq(t, a.SystemPrompt, system, "a")
	eq(t, b.SystemPrompt, system, "b")
}

func TestSkillsRideInFirstUserMessage(t *testing.T) {
	h := []llm.Message{user("the alert text"), {Role: "assistant", Content: llm.Content{Text: "working on it"}}}
	out := AssembleRequest(h, system, nil, []*skills.Skill{bodySkill("oomkilled", "check the limit")}, bud)
	eq(t, len(out.Messages), 2, "count")
	eq(t, out.Messages[0].Role, "user", "role")
	if !regexp.MustCompile(`--- skill: oomkilled ---\ncheck the limit\n--- end skill: oomkilled ---`).MatchString(out.Messages[0].Content.Text) ||
		!strings.Contains(out.Messages[0].Content.Text, "the alert text") {
		t.Fatalf("got %q", out.Messages[0].Content.Text)
	}
	if !reflect.DeepEqual(out.Messages[1], h[1]) {
		t.Fatal("second message touched")
	}
	eqStrs(t, out.SkillsUsed, []string{"oomkilled"})
}

func TestBlockFirstMessageGetsTextBlock(t *testing.T) {
	h := []llm.Message{{Role: "user", Content: llm.Content{Blocks: []llm.ContentBlock{{Type: "text", Text: "the alert text"}}}}}
	m := InjectSkills(h, []*skills.Skill{bodySkill("s", "advice")})[0]
	if len(m.Content.Blocks) != 2 || m.Content.Blocks[0].Type != "text" || !strings.Contains(m.Content.Blocks[0].Text, "--- skill: s ---") || m.Content.Blocks[1].Text != "the alert text" {
		t.Fatalf("got %+v", m.Content)
	}
	eq(t, len(h[0].Content.Blocks), 1, "input unmodified")
}

func TestNonUserFirstMessageGetsOwnSkillMessage(t *testing.T) {
	out := InjectSkills([]llm.Message{{Role: "assistant", Content: llm.Content{Text: "orphan"}}}, []*skills.Skill{bodySkill("s", "advice")})
	eq(t, len(out), 2, "len")
	eq(t, out[0].Role, "user", "role")
}

func TestNoSkillsHistoryUntouched(t *testing.T) {
	h := []llm.Message{user("a")}
	out := InjectSkills(h, nil)
	eq(t, len(out), 1, "len")
	if !reflect.DeepEqual(out[0], h[0]) {
		t.Fatal("history changed")
	}
}

// The realistic squeeze is a huge pinned tool result, not a huge skill.
func TestSmallWindowDropsMatchedNotAlways(t *testing.T) {
	h := []llm.Message{user("alert"), toolResult("t1", strings.Repeat("z", 66_000))}
	sk := []*skills.Skill{bodySkill("rca-format", strings.Repeat("f", 6_000), true), bodySkill("oomkilled", strings.Repeat("m", 2_000))}
	big := AssembleRequest(h, system, nil, sk, bud)
	small := AssembleRequest(h, system, nil, sk, Budget{ContextTokens: 32_000, ReserveTokens: 9_120})
	eqStrs(t, big.SkillsUsed, []string{"rca-format", "oomkilled"})
	eqStrs(t, small.SkillsUsed, []string{"rca-format"})
	eqStrs(t, small.SkillsDropped, []string{"oomkilled"})
}

func TestTightWindowKeepsAlwaysOverSmallerMatched(t *testing.T) {
	h := []llm.Message{user("alert"), toolResult("t1", strings.Repeat("z", 60_000))}
	sk := []*skills.Skill{bodySkill("rca-format", strings.Repeat("f", 1_834), true), bodySkill("rollout-stuck", strings.Repeat("r", 558)), bodySkill("pod-pending", strings.Repeat("p", 563))}
	out := AssembleRequest(h, system, nil, sk, Budget{ContextTokens: 32_000, ReserveTokens: 9_120})
	if !strings.Contains(strings.Join(out.SkillsUsed, ","), "rca-format") || strings.Contains(strings.Join(out.SkillsDropped, ","), "rca-format") {
		t.Fatalf("output format dropped: %v", out.SkillsUsed)
	}
}

func TestToolSchemasChargedToBudget(t *testing.T) {
	h := []llm.Message{user("alert")}
	bare := AssembleRequest(h, system, nil, nil, bud)
	with := AssembleRequest(h, system, []llm.ToolDefinition{{Name: "k8s_list_pods", Description: "list pods", InputSchema: json.RawMessage(`{"type":"object"}`)}}, nil, bud)
	if with.EstimatedTokens <= bare.EstimatedTokens {
		t.Fatal("tools not charged")
	}
}
