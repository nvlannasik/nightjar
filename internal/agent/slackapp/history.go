package slackapp

import (
	"context"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// lastAssistantText is the last thing the agent said in the thread, "" for nothing (or an unreadable
// memory). The remediation gate needs it: "ya" only means "do it" when something was proposed. Read
// BEFORE the current turn runs; afterwards this turn's own reply is the last assistant message.
func (a *App) lastAssistantText(ctx context.Context, thread string) string {
	h, err := a.Mem.Get(ctx, thread)
	if err != nil {
		return ""
	}
	for i := len(h) - 1; i >= 0; i-- {
		if h[i].Role != "assistant" {
			continue
		}
		text := h[i].Content.Text
		if h[i].Content.Blocks != nil {
			text = loop.ExtractText(h[i].Content.Blocks)
		}
		if jsstr.Trim(text) != "" {
			return text
		}
	}
	return ""
}

// LastToolResult is the thread's latest result of tool, "" for none (TS lastToolResultIn). A result is
// paired to its tool_use by id: it lives in the user message after the call. For the cluster tour,
// whose tables are built from the inventory the tool returned rather than from the model's prose.
func LastToolResult(history []wire.Message, tool string) string {
	ids := map[string]bool{}
	for _, m := range history {
		for _, b := range m.Content.Blocks {
			if b.Type == "tool_use" && b.Name == tool && b.ID != "" {
				ids[b.ID] = true
			}
		}
	}
	for i := len(history) - 1; i >= 0; i-- {
		bs := history[i].Content.Blocks
		for j := len(bs) - 1; j >= 0; j-- {
			if b := bs[j]; b.Type == "tool_result" && b.ToolUseID != "" && ids[b.ToolUseID] {
				return b.Content
			}
		}
	}
	return ""
}

func flowFacts(t tour) []string { return onboarding.FlowFacts(t.model, t.ns) }
