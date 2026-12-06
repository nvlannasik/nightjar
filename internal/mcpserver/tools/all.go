// Package tools assembles the tool families.
package tools

import (
	"net/http"
	"sort"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/alertmanager"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/capacity"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/describe"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/inspect"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/list"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/logs"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s/write"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/loki"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/prometheus"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/tracing"
)

// Deps are the shared clients the families need (later tasks add fields).
type Deps struct {
	// HTTP is the client every HTTP upstream (Prometheus, Alertmanager, tracing, Loki) uses; the
	// per-request timeout is applied by mcpserver.HTTPClient. Nil means http.DefaultClient.
	HTTP *http.Client
	// K8s are the Kubernetes API clients (k8s.Unavailable when the configuration could not be loaded).
	K8s *k8s.Clients
}

// All returns every tool, write tools included (the registry hides them unless enabled), in
// catalog order.
func All(cfg mcpserver.Config, d Deps) []mcpserver.Tool {
	var all []mcpserver.Tool
	// each family adds one line
	all = append(all, prometheus.Tools(cfg, d.HTTP)...)
	all = append(all, alertmanager.Tools(cfg, d.HTTP)...)
	all = append(all, tracing.Tools(cfg, d.HTTP)...)
	all = append(all, loki.Tools(cfg, d.HTTP)...)
	all = append(all, list.Tools(d.K8s, cfg)...)
	all = append(all, describe.Tools(d.K8s, cfg)...)
	all = append(all, inspect.Tools(d.K8s, cfg)...)
	all = append(all, logs.Tools(d.K8s, cfg)...)
	all = append(all, capacity.Tools(d.K8s, cfg, d.HTTP)...)
	all = append(all, write.Tools(d.K8s, cfg)...)
	pos := map[string]int{}
	for i, n := range mcpserver.CatalogNames() {
		pos[n] = i
	}
	sort.SliceStable(all, func(i, j int) bool { return pos[all[i].Name] < pos[all[j].Name] })
	return all
}
