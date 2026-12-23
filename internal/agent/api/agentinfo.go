package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/budget"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/prompts"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/subagent"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

var (
	errNoSkill  = &apiError{http.StatusNotFound, "not_found", "no such skill", 0}
	errNoSkills = errors.New("no skill registry")
	skillNameRE = regexp.MustCompile(`^[a-z0-9-]{1,128}$`)
	noModel     = "—" // the model of a backend that names none, as the TS page showed it
)

// skills is the loaded registry, nil before the agent has built it (the API is built first).
func (h *handlers) skills() *skills.Registry {
	if h.d.Skills == nil {
		return nil
	}
	return h.d.Skills()
}

// prompt is the core system prompt this process sends: the one the investigation loop was built with.
func (h *handlers) prompt() string { return prompts.Static(h.d.Config.Subagents.Enabled) }

var (
	fenceOpen   = regexp.MustCompile("^```[^`]*$")
	fenceClose  = regexp.MustCompile("^```\\s*$")
	headingTwo  = regexp.MustCompile(`^##\s+(.*)$`)
	headingMark = strings.NewReplacer("`", "", "*", "")
)

// sections are the prompt's `##` headings by the dashboard's outline rule: a line that starts with ``` and holds
// no further backtick opens a fence (the info string is anything else), ``` alone closes it, and a heading inside one is a comment.
func sections(prompt string) []string {
	out := []string{}
	fenced := false
	for _, line := range strings.Split(prompt, "\n") {
		if fenced {
			fenced = !fenceClose.MatchString(line)
			continue
		}
		if fenceOpen.MatchString(line) {
			fenced = true
			continue
		}
		if m := headingTwo.FindStringSubmatch(line); m != nil {
			if t := strings.TrimSpace(headingMark.Replace(m[1])); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

func lines(s string) int { return strings.Count(s, "\n") + 1 }

// GetAgentPrompt answers the core prompt as this process holds it, with its sizes.
func (h *handlers) GetAgentPrompt(context.Context, gen.GetAgentPromptRequestObject) (gen.GetAgentPromptResponseObject, error) {
	p := h.prompt()
	return gen.GetAgentPrompt200JSONResponse{Body: p, Lines: lines(p), Chars: jsstr.Len16(p), Tokens: budget.EstimateTokens(p)}, nil
}

// GetAgentSkill answers one playbook. A name that could not be a skill's is not looked up.
func (h *handlers) GetAgentSkill(ctx context.Context, req gen.GetAgentSkillRequestObject) (gen.GetAgentSkillResponseObject, error) {
	reg := h.skills()
	if reg == nil {
		return nil, h.unavailable(ctx, "read skills", errNoSkills)
	}
	if !skillNameRE.MatchString(req.Name) {
		return nil, errNoSkill
	}
	for _, s := range reg.All() {
		if s.Name == req.Name {
			return gen.GetAgentSkill200JSONResponse{Name: s.Name, Description: s.Description, When: s.WhenSource, Always: s.When == nil,
				Chars: s.Chars, Body: s.Body, MaxChars: skills.SkillMaxChars}, nil
		}
	}
	return nil, errNoSkill
}

// backendSpecs is the backends the loop's budget is resolved over: the router's registry, else the one provider.
func (h *handlers) backendSpecs() []llm.Spec {
	if r := h.d.Routes; r != nil && len(r.Backends) > 0 {
		return r.Backends
	}
	p := h.d.Config.LLM.Provider
	return []llm.Spec{{Name: p, Kind: p}}
}

// GetAgentContext answers what the model is given besides the conversation: the core prompt, the playbooks and
// the window each backend leaves. The tool list is the API's own (kept a minute); one that cannot be read is
// said in tools_error and counts as no tools.
func (h *handlers) GetAgentContext(ctx context.Context, _ gen.GetAgentContextRequestObject) (gen.GetAgentContextResponseObject, error) {
	reg := h.skills()
	if reg == nil {
		return nil, h.unavailable(ctx, "read skills", errNoSkills)
	}
	prompt := h.prompt()
	core := budget.EstimateTokens(prompt)
	out := gen.AgentContext{Core: gen.CoreBudget{Lines: lines(prompt), Chars: jsstr.Len16(prompt), Tokens: core, Sections: sections(prompt)},
		SkillMaxChars: skills.SkillMaxChars, Skills: []gen.SkillSummary{}, Backends: []gen.BackendBudget{}}
	for _, s := range reg.All() {
		out.Skills = append(out.Skills, gen.SkillSummary{Name: s.Name, Description: s.Description, When: s.WhenSource, Always: s.When == nil, Chars: s.Chars})
	}
	tools, err := h.toolList(ctx)
	if err != nil {
		out.ToolsError = h.toolsError(ctx, err) // the tool share is unknown: counted as none, and said
	} else {
		// What an investigation of the local cluster is offered, not every tool the server lists: no [WRITE] tool,
		// and the delegate when subagents are on (the loop reads the same two functions).
		tools = subagent.WithDelegateTool(subagent.WithoutWrites(tools), h.d.Config.Subagents, 0, subagent.NoToolBudget)
	}
	overhead := budget.Overhead(prompt, tools)
	maxOut := h.d.Config.LLM.MaxTokens
	for _, s := range h.backendSpecs() {
		model := s.Model
		if model == "" {
			model = noModel
		}
		b := budget.Budget{ContextTokens: budget.WindowOf(s), ReserveTokens: budget.OutputOf(s, maxOut) + budget.BudgetSafetyMargin}
		out.Backends = append(out.Backends, gen.BackendBudget{Name: s.Name, Model: model, Window: b.ContextTokens, Reserve: b.ReserveTokens,
			Core: core, Tools: overhead - core, Available: b.Available(overhead)})
	}
	// The request is built before the router picks a backend, so it must fit the smallest window and leave the
	// largest output: the loop's own budget, with the tools a run has (boot checks the server's whole list).
	eff := budget.ResolveBudget(h.d.Routes, h.d.Config.LLM.Provider, maxOut)
	out.Effective = gen.EffectiveBudget{Backend: eff.Smallest, Available: eff.Available(overhead)}
	return gen.GetAgentContext200JSONResponse(out), nil
}
