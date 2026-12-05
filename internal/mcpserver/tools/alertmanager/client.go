// Package alertmanager ports devops-mcp-server/src/tools/alertmanager.
package alertmanager

import (
	"net/http"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

func newClient(cfg mcpserver.Config, hc *http.Client) *mcpserver.HTTPClient {
	return mcpserver.NewHTTPClient(hc, cfg.Alertmanager, cfg.UpstreamTimeout)
}
