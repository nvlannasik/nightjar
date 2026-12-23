package api

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/budget"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/prompts"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/subagent"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

func skillFile(name, when, body string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte("---\nname: " + name + "\ndescription: about " + name + "\nwhen: " + when + "\n---\n" + body)}
}

func testSkills(t *testing.T) *skills.Registry {
	t.Helper()
	r, err := skills.Load(fstest.MapFS{
		"oom.md":  skillFile("oomkilled", "oomkill|exit code 137", "1. describe the pod"),
		"rca.md":  skillFile("rca-format", "always", "*Root Cause*"),
		"wide.md": skillFile("wide", "wide", "café \U0001F600"), // 1 emoji = 2 UTF-16 units
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func fixedSkills(r *skills.Registry) func() *skills.Registry {
	return func() *skills.Registry { return r }
}

func ctxRig(t *testing.T, cfg config.Config, routes *llm.Registry, l *toolList) *rig {
	t.Helper()
	return newRig(t, func(d *Deps) {
		d.Config, d.Routes, d.Skills = cfg, routes, fixedSkills(testSkills(t))
		if l != nil {
			d.LocalTools = l.list
		}
	})
}

func routerCfg(maxTokens int, subagents bool) config.Config {
	return config.Config{LLM: config.LLM{Provider: "router", MaxTokens: maxTokens}, Subagents: config.Subagents{Enabled: subagents}}
}

func twoBackends() *llm.Registry {
	return &llm.Registry{Backends: []llm.Spec{
		{Name: "light", Kind: llm.KindOpenAI, Model: "qwen", ContextTokens: 32_000, MaxTokens: 2000},
		{Name: "heavy", Kind: llm.KindClaude, Model: "opus"}}, Heavy: []string{"heavy"}, Light: []string{"light"}}
}

// What an investigation of the local cluster is offered: no [WRITE] tool, and the delegate when subagents are
// on. In a strict registry the boot check lists tools with no cluster bound, so it has no k8s_ tool at all.
func TestContextEffectiveBudgetIsWhatAnInvestigationHas(t *testing.T) {
	tools := []wire.ToolDefinition{
		{Name: "prom_query", Description: "Run a query."}, {Name: "k8s_list_pods", Description: "List pods."},
		{Name: "k8s_restart", Description: "[WRITE] Restart a deployment, with a long description to weigh something."}}
	cfg, routes := routerCfg(8000, true), twoBackends()
	r := ctxRig(t, cfg, routes, &toolList{tools: tools})
	code, body := r.getDev("/agent/context")
	if code != 200 {
		t.Fatal(code, body)
	}
	got := sameJSON[gen.AgentContext](t, body)
	prompt := prompts.Static(true)
	b := budget.ResolveBudget(routes, "router", 8000)
	// the run: the loop drops [WRITE] and offers the delegate to a lead
	offered := []wire.ToolDefinition{tools[0], tools[1], subagent.DelegateToolDef(cfg.Subagents)}
	run := b.Available(budget.Overhead(prompt, offered))
	every := b.Available(budget.Overhead(prompt, tools))
	boot := b.Available(budget.Overhead(prompt, tools[:1]))
	if got.Effective.Available != run || got.Effective.Backend != "light" {
		t.Errorf("effective %+v, an investigation has %d", got.Effective, run)
	}
	if run == every || run == boot || every == boot {
		t.Errorf("the fixture cannot tell the figures apart: run %d, every tool %d, boot %d", run, every, boot)
	}
	for _, bb := range got.Backends {
		if bb.Tools != budget.Overhead(prompt, offered)-budget.EstimateTokens(prompt) {
			t.Errorf("%s counts %d tool tokens", bb.Name, bb.Tools)
		}
	}
	if got.Core.Tokens != budget.EstimateTokens(prompt) || got.Core.Chars != jsstr.Len16(prompt) || got.Core.Lines != strings.Count(prompt, "\n")+1 {
		t.Errorf("core %+v", got.Core)
	}
	if got.SkillMaxChars != skills.SkillMaxChars || got.ToolsError != nil {
		t.Errorf("%+v", got)
	}
}

func TestContextBackendsHaveTheirOwnWindowAndReserve(t *testing.T) {
	tools := []wire.ToolDefinition{{Name: "k8s_list_pods"}}
	r := ctxRig(t, routerCfg(8000, false), twoBackends(), &toolList{tools: tools})
	_, body := r.getDev("/agent/context")
	got := sameJSON[gen.AgentContext](t, body)
	if len(got.Backends) != 2 || got.Backends[0].Name != "light" || got.Backends[1].Name != "heavy" {
		t.Fatalf("%+v", got.Backends)
	}
	light, heavy := got.Backends[0], got.Backends[1]
	if light.Window != 32_000 || heavy.Window != 200_000 || light.Reserve != 2000+budget.BudgetSafetyMargin || heavy.Reserve != 8000+budget.BudgetSafetyMargin {
		t.Errorf("%+v", got.Backends)
	}
	for _, b := range got.Backends {
		if b.Available != b.Window-b.Reserve-b.Core-b.Tools || b.Core != got.Core.Tokens || b.Tools <= 0 {
			t.Errorf("%+v", b)
		}
	}
	// a window can be too small for its prompt: the number is reported as it is
	small := &llm.Registry{Backends: []llm.Spec{{Name: "tiny", Kind: llm.KindOpenAI, ContextTokens: 1000}}}
	_, body = ctxRig(t, routerCfg(8000, false), small, nil).getDev("/agent/context")
	if g := sameJSON[gen.AgentContext](t, body); g.Backends[0].Available >= 0 || g.Effective.Available != g.Backends[0].Available {
		t.Errorf("a small window is negative: %+v", g.Effective)
	}
}

func TestContextASingleProviderIsOneRow(t *testing.T) {
	cfg := config.Config{LLM: config.LLM{Provider: "claude", MaxTokens: 4000}}
	_, body := ctxRig(t, cfg, nil, &toolList{}).getDev("/agent/context")
	g := sameJSON[gen.AgentContext](t, body)
	if len(g.Backends) != 1 || g.Backends[0].Name != "claude" || g.Backends[0].Window != 200_000 || g.Backends[0].Tools != 0 || g.Effective.Backend != "claude" {
		t.Errorf("%+v", g)
	}
}

func TestContextSkillsAreCountedLikeTheRegistry(t *testing.T) {
	_, body := ctxRig(t, routerCfg(8000, false), twoBackends(), &toolList{}).getDev("/agent/context")
	g := sameJSON[gen.AgentContext](t, body)
	if len(g.Skills) != 3 || g.Skills[0].Name != "oomkilled" || g.Skills[0].Always || g.Skills[0].When != "oomkill|exit code 137" || !g.Skills[1].Always || g.Skills[1].When != "always" {
		t.Fatalf("%+v", g.Skills)
	}
	for _, s := range testSkills(t).All() {
		for _, got := range g.Skills {
			if got.Name == s.Name && got.Chars != s.Chars {
				t.Errorf("%s: %d, registry says %d", s.Name, got.Chars, s.Chars)
			}
		}
	}
}

func TestContextSaysAToolListThatCannotBeReadAndStillAnswers(t *testing.T) {
	l := &toolList{err: errors.New(`Post "http://mcp:3000/mcp?token=SECRET-q": connection refused`)}
	code, body := ctxRig(t, routerCfg(8000, false), twoBackends(), l).getDev("/agent/context")
	g := sameJSON[gen.AgentContext](t, body)
	if code != 200 || g.ToolsError == nil || !strings.Contains(*g.ToolsError, "connection refused") || strings.Contains(body, "SECRET-q") {
		t.Fatalf("%d %s", code, body)
	}
	if g.Backends[0].Tools != 0 {
		t.Errorf("an unread list is not counted as zero tools without saying so: %+v", g.Backends[0])
	}
	_, body = newRig(t, func(d *Deps) {
		d.Config, d.Routes, d.Skills = routerCfg(8000, false), twoBackends(), fixedSkills(testSkills(t))
	}).getDev("/agent/context")
	if g := sameJSON[gen.AgentContext](t, body); g.ToolsError == nil {
		t.Error("no tool source is said too")
	}
}

func TestContextWithoutSkillsIs503AndNeedsDeveloper(t *testing.T) {
	r := newRig(t, func(d *Deps) { d.Config = routerCfg(8000, false) })
	if code, _ := r.getDev("/agent/context"); code != 503 {
		t.Errorf("%d", code)
	}
	if code, _ := r.getAs("read_only", "/agent/context"); code != 403 {
		t.Errorf("%d", code)
	}
}

func TestPromptIsTheStringThisProcessSendsAndItsSections(t *testing.T) {
	r := ctxRig(t, routerCfg(8000, true), nil, nil)
	code, body := r.getDev("/agent/prompt")
	p := sameJSON[gen.GetAgentPrompt200JSONResponse](t, body)
	want := prompts.Static(true)
	if code != 200 || p.Body != want || p.Chars != jsstr.Len16(want) || p.Tokens != budget.EstimateTokens(want) || p.Lines != strings.Count(want, "\n")+1 {
		t.Errorf("%d %d/%d", code, p.Chars, len(want))
	}
	_, body = r.getDev("/agent/context")
	if g := sameJSON[gen.AgentContext](t, body); len(g.Core.Sections) == 0 || g.Core.Sections == nil {
		t.Errorf("sections: %v", g.Core.Sections)
	}
}

func TestSectionsAreTheTwoHashHeadingsOutsideFences(t *testing.T) {
	text := "# Title\n\n## Role\ntext\n```bash\n## not a heading\n# comment\n```\n### Deeper\n## Output  \n##Nospace\n## Last"
	got := sections(text)
	if strings.Join(got, "|") != "Role|Output|Last" {
		t.Errorf("%q", got)
	}
	if got := sections("no headings"); got == nil || len(got) != 0 {
		t.Errorf("no headings is [], never nil: %#v", got)
	}
}

func TestSkillByNameAndTheNamesThatAreNotLookedUp(t *testing.T) {
	r := ctxRig(t, routerCfg(8000, false), nil, nil)
	code, body := r.getDev("/agent/skills/wide")
	s := sameJSON[gen.Skill](t, body)
	if code != 200 || s.Name != "wide" || s.Body != "café \U0001F600" || s.MaxChars != skills.SkillMaxChars || s.Always || s.When != "wide" {
		t.Fatalf("%d %+v", code, s)
	}
	for _, c := range testSkills(t).All() {
		if c.Name == "wide" && s.Chars != c.Chars {
			t.Errorf("chars %d vs %d", s.Chars, c.Chars)
		}
	}
	if code, body := r.getDev("/agent/skills/rca-format"); code != 200 || !strings.Contains(body, `"always":true`) {
		t.Errorf("%d %s", code, body)
	}
	long := strings.Repeat("a", 129)
	for _, n := range []string{"missing", "UPPER", "a_b", "a%2Fb", "..%2Fetc", "%00", long} {
		if code, body := r.getDev("/agent/skills/" + n); code != 404 || !strings.Contains(body, `"not_found"`) {
			t.Errorf("%q: %d %s", n, code, body)
		}
	}
	if code, _ := r.getAs("read_only", "/agent/skills/wide"); code != 403 {
		t.Errorf("%d", code)
	}
}

// The dashboard's outline opens a fence on a line that is ``` and a language word only, and closes it on ```
// alone; text after the fence mark does not open one.
func TestSectionsUseTheOutlinesFenceRule(t *testing.T) {
	text := "## One\n```not a fence opener\n## Two\n```go\n## inside\n```\n## Three\n## Four with \x60ticks\x60 and *stars*"
	// the info string is anything without a backtick, so the first line opens a fence and hides "Two"
	if got := strings.Join(sections(text), "|"); got != "One|Three|Four with ticks and stars" {
		t.Errorf("%q", got)
	}
}
