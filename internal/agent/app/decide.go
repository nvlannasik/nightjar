package app

import (
	"context"

	"github.com/nvlannasik/nightjar/internal/agent/api"
)

// beginDecision is approval.Flow.Begin: a decision from the dashboard joins the Slack app's tracked work (the
// shutdown waits for its write, as for a click) and refuses once the agent is stopping. Stopping is set by
// Shutdown's first step, before the HTTP server closes and long before the drain ends, so a decision that
// arrives while the agent winds down is refused before it claims anything.
func (a *Agent) beginDecision(ctx context.Context) (context.Context, func(), bool) {
	if a.stopping.Load() {
		return nil, nil, false
	}
	return a.app.Begin(ctx)
}

// decider is api.Deps.Decider: the approval flow, which is built after the API, never a typed nil.
func (a *Agent) decider() api.FixDecider {
	if a.flow == nil {
		return nil
	}
	return a.flow
}

// asker is api.Deps.Asker: the Slack app, which is built after the API, never a typed nil.
func (a *Agent) asker() api.ThreadAsker {
	if a.app == nil {
		return nil
	}
	return a.app
}
