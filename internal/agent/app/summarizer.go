package app

import (
	"context"

	"github.com/nvlannasik/nightjar/internal/agent/summary"
)

// summarizer is the headline-and-cause step after the store; nil without a database (nothing to write to).
func (a *Agent) summarizer() func(context.Context, int64) error {
	if a.pool == nil {
		return nil
	}
	return summary.New(a.llm, a.recorder, a.usage, summary.NewStore(a.pool)).Summarize
}
