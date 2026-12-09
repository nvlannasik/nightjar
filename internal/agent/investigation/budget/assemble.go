package budget

import (
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

// InjectSkills prepends one delimited block per skill to the first user message.
//
// NOT the system prompt: Claude caches the whole system prompt as one ephemeral block, so a
// prompt that varies per investigation is a guaranteed cache miss plus a rewrite at 1.25x. Riding
// in the messages also leaves the SQS contract untouched and survives toOpenAIMessages, which
// joins a user message's text blocks. The input is not modified.
func InjectSkills(messages []llm.Message, sel []*skills.Skill) []llm.Message {
	if len(sel) == 0 || len(messages) == 0 {
		return messages
	}
	parts := make([]string, len(sel))
	for i, s := range sel {
		parts[i] = "--- skill: " + s.Name + " ---\n" + s.Body + "\n--- end skill: " + s.Name + " ---"
	}
	block := strings.Join(parts, "\n\n")

	first := messages[0]
	if first.Role != "user" { // a skill block silently dropped is worse than an extra message
		return append([]llm.Message{{Role: "user", Content: llm.Content{Text: block}}}, messages...)
	}
	if first.Content.Blocks == nil {
		first.Content = llm.Content{Text: block + "\n\n" + first.Content.Text}
	} else {
		first.Content = llm.Content{Blocks: append([]llm.ContentBlock{{Type: "text", Text: block}}, first.Content.Blocks...)}
	}
	return append([]llm.Message{first}, messages[1:]...)
}

// AssembledRequest is the single owner's answer to what goes into an LLM request.
type AssembledRequest struct {
	Messages []llm.Message
	// SystemPrompt is returned untouched, byte for byte: see InjectSkills.
	SystemPrompt    string
	SkillsUsed      []string
	SkillsDropped   []string
	MessagesDropped int
	EstimatedTokens int
}

// AssembleRequest fits history and skills to the budget (the system prompt and tool schemas are
// charged first) and puts the surviving skills in the first user message.
func AssembleRequest(history []llm.Message, systemPrompt string, tools []llm.ToolDefinition, sel []*skills.Skill, b Budget) AssembledRequest {
	overhead := Overhead(systemPrompt, tools)
	fit := FitToBudget(history, sel, b.ContextTokens-b.ReserveTokens-overhead)
	msgs := InjectSkills(fit.History, fit.Skills)

	est := overhead
	for _, m := range msgs {
		est += EstimateMessage(m)
	}
	used := make([]string, len(fit.Skills))
	for i, s := range fit.Skills {
		used[i] = s.Name
	}
	return AssembledRequest{Messages: msgs, SystemPrompt: systemPrompt, SkillsUsed: used, SkillsDropped: fit.SkillsDropped, MessagesDropped: fit.MessagesDropped, EstimatedTokens: est}
}

// Overhead is what a request spends before any history: the system prompt and the tool schemas
// (TS estimateTokens(prompt) + estimateTokens(JSON.stringify(tools))). With no tools, the prompt only.
func Overhead(systemPrompt string, tools []llm.ToolDefinition) int {
	n := EstimateTokens(systemPrompt)
	if len(tools) > 0 {
		n += EstimateTokens(jsonUnits(tools))
	}
	return n
}
