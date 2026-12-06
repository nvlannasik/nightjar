package capacity

import (
	"net/http"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/prometheus"
)

// Tools returns the three capacity tools. They are named k8s_* although the package is capacity:
// the model reaches for them next to the other cluster tools, and two of them join Prometheus.
func Tools(c *k8s.Clients, cfg mcpserver.Config, hc *http.Client) []mcpserver.Tool {
	prom := prometheus.NewClient(cfg, hc)
	return []mcpserver.Tool{unusedTool(c), recommendTool(c, prom), nodePodsTool(c, prom)}
}
