package alertmanager

import (
	"context"
	"net/http"
	"net/url"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// Tools returns alertmanager_get_alerts.
func Tools(cfg mcpserver.Config, hc *http.Client) []mcpserver.Tool {
	c := newClient(cfg, hc)
	return []mcpserver.Tool{mcpserver.Def("alertmanager_get_alerts", func(ctx context.Context, a mcpserver.Args) (any, error) {
		// Explicit rather than the server's defaults: suppressed alerts must come back so
		// alertStatus can label them. `filter` is repeated, as Alertmanager wants.
		p := url.Values{"active": {"true"}, "silenced": {"true"}, "inhibited": {"true"}}
		for _, f := range a.Strings("filter") {
			p.Add("filter", f)
		}
		body, err := c.Get(ctx, "/api/v2/alerts/groups", p)
		if err != nil {
			return nil, mcpserver.WithUpstream("alertmanager", "Failed to get Alertmanager alerts", err)
		}
		return shapeGroups(body, maxDetailAlerts)
	})}
}
