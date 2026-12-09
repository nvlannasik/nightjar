package llm

import (
	"context"
	"sync/atomic"
)

// Route names.
const (
	RouteHeavy = "heavy"
	RouteLight = "light"
)

// RouteContext is the workload class of one investigation, carried in its context. Escalated is
// sticky: once a call falls up into the heavy tier the rest of the investigation skips the light
// one. Delegates sharing the context share the flag; a new WithRoute starts clean, so one
// investigation's escalation never reaches another.
type RouteContext struct {
	Route     string
	escalated atomic.Bool
}

// Escalated reports whether this investigation has crossed into the heavy tier.
func (rc *RouteContext) Escalated() bool { return rc.escalated.Load() }

func (rc *RouteContext) escalate() { rc.escalated.Store(true) }

type routeKey struct{}

// WithRoute returns a context for a new investigation of the given route.
func WithRoute(ctx context.Context, route string) context.Context {
	return context.WithValue(ctx, routeKey{}, &RouteContext{Route: route})
}

// RouteOf is the context's route, or nil (the router treats that as the heavy chain).
func RouteOf(ctx context.Context) *RouteContext {
	rc, _ := ctx.Value(routeKey{}).(*RouteContext)
	return rc
}
