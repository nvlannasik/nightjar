// Package inspect holds the Kubernetes readers that answer "what is happening here": pods, events,
// rollout progress, a ServiceAccount's permissions, cluster health and inventory, what changed
// and what a name is.

package inspect

import (
	"context"
	"fmt"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// Tools returns the tools of this package.
func Tools(c *k8s.Clients, cfg mcpserver.Config) []mcpserver.Tool { return toolsAt(c, cfg, time.Now) }

// toolsAt is Tools with the clock the time-dependent tools (health, timeline) read, so a test
// can pin it.
func toolsAt(c *k8s.Clients, cfg mcpserver.Config, now func() time.Time) []mcpserver.Tool {
	return append([]mcpserver.Tool{
		podsTool(c, cfg), eventsTool(c, cfg), rolloutTool(c), saPermissionsTool(c),
		healthTool(c, cfg, now), inventoryTool(c), correlateTool(c), changesTool(c, now), findTool(c, cfg),
	}, crdTools(c)...)
}

type eventRow struct {
	Type      string           `json:"type,omitempty"`
	Reason    string           `json:"reason,omitempty"`
	Message   string           `json:"message,omitempty"`
	Object    string           `json:"object"`
	Count     int32            `json:"count,omitempty"`
	FirstTime mcpserver.JSTime `json:"firstTime"`
	LastTime  mcpserver.JSTime `json:"lastTime"`
}

func eventsTool(c *k8s.Clients, cfg mcpserver.Config) mcpserver.Tool {
	return k8s.DefNS(c, "k8s_list_events", "Failed to list events", k8s.Path("/api/v1", "events"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
		since, err := mcpserver.PositiveInt(a, "since_minutes", 0)
		if err != nil {
			return nil, err
		}
		opts := k8s.Limited(cfg)
		opts.FieldSelector = a.Str("field_selector")
		res, err := kc.CoreV1().Events(k8s.Namespace(a)).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		cutoff := time.Now().Add(-time.Duration(since) * time.Minute).UnixMilli()
		rows := []eventRow{}
		for i := range res.Items {
			e := &res.Items[i]
			if since > 0 && !e.LastTimestamp.IsZero() && e.LastTimestamp.UnixMilli() < cutoff {
				continue
			}
			rows = append(rows, eventRow{e.Type, e.Reason, e.Message, fmt.Sprintf("%s/%s", e.InvolvedObject.Kind, e.InvolvedObject.Name),
				e.Count, mcpserver.JSTime{Time: e.FirstTimestamp.Time}, mcpserver.JSTime{Time: e.LastTimestamp.Time}})
		}
		return rows, nil
	})
}
