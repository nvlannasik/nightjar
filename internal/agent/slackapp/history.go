package slackapp

import (
	"context"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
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

func flowFacts(t tour) []string { return onboarding.FlowFacts(t.model, t.ns) }
