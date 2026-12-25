package app

import (
	"context"
	"errors"

	"github.com/nvlannasik/nightjar/internal/agent/api"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
)

// convSource is the conversation store the dashboard reads: the agent's own, looked up when a read is made,
// so the API does not depend on when the agent builds it.
type convSource struct{ a *Agent }

var _ api.ConversationReader = convSource{}

var errNoConversations = errors.New("conversation memory is not built")

func (c convSource) List(ctx context.Context, limit int) ([]memory.ThreadSummary, error) {
	if c.a.mem == nil {
		return nil, errNoConversations
	}
	return c.a.mem.List(ctx, limit)
}

func (c convSource) Inspect(ctx context.Context, thread string) (*memory.ThreadMemory, error) {
	if c.a.mem == nil {
		return nil, errNoConversations
	}
	return c.a.mem.Inspect(ctx, thread)
}

func (c convSource) InProcess() bool { return c.a.mem == nil || c.a.mem.InProcess() }

func (c convSource) GetChannel(ctx context.Context, thread string) (string, error) {
	if c.a.mem == nil {
		return "", errNoConversations
	}
	return c.a.mem.GetChannel(ctx, thread)
}
