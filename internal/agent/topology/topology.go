// Package topology is what this running process is configured to talk to, for the dashboard's Topology page
// (TS dashboard/topology.ts). Build is an allowlist: it names every field it emits, one at a time, and never
// iterates the config or filters a known-bad set out of it. A denylist is right until the next secret is
// added and fails silently; TestTopologyNeverLeaks fails when this stops being an allowlist.
package topology

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// Node is one dependency. Detail is already redacted, and Meta carries secret presence and flags, never a value.
type Node struct {
	ID         *string `json:"id"` // set where the map anchors an edge to this node
	Label      string  `json:"label"`
	Detail     string  `json:"detail"`
	Meta       string  `json:"meta"`
	Configured bool    `json:"configured"`
	Icon       *string `json:"icon"`
	Children   []Store `json:"children"`
}

// BackendNode is one backend of the LLM router.
type BackendNode struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Model     string `json:"model"`
	Endpoint  string `json:"endpoint"`
	Route     string `json:"route"` // heavy | light | unrouted
	ViaWorker bool   `json:"via_worker"`
}

// Topology is the page's data. ToolsError is the caller's: Build is handed a tool list, not a way to read one.
type Topology struct {
	Inbound       []Node        `json:"inbound"`
	Outbound      []Node        `json:"outbound"`
	Provider      string        `json:"provider"`
	RegistryError *string       `json:"registry_error"`
	ToolsError    *string       `json:"tools_error"`
	ActiveClient  *Node         `json:"active_client"` // only for a provider that is not the router
	Backends      []BackendNode `json:"backends"`
	Capabilities  []Capability  `json:"capabilities"`
}

const (
	sqsResponseID = "sqs-response"
	workerID      = "llm-worker"
	mcpID         = "devops-mcp-server"
	viaWorker     = "via llm-worker (SQS)"
)

func ptr(s string) *string { return &s }

// present is secret presence, never value. Every secret goes through here.
func present(v string) string {
	if strings.TrimSpace(v) == "" {
		return "not set"
	}
	return "set"
}

func secs(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) }

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// Build is the allowlist. routes is the router registry (nil unless the provider is the router) and routesErr
// why it could not be parsed.
func Build(cfg config.Config, routes *llm.Registry, routesErr error, tools []wire.ToolDefinition) Topology {
	t := Topology{Inbound: inbound(cfg), Outbound: outbound(cfg, routes), Provider: cfg.LLM.Provider, ActiveClient: activeClient(cfg),
		Backends: []BackendNode{}, Capabilities: Families(tools)}
	if routesErr != nil {
		t.RegistryError = ptr(routesErr.Error())
	}
	if routes != nil {
		for _, b := range routes.Backends {
			t.Backends = append(t.Backends, backend(b, routes))
		}
	}
	return t
}

func inbound(cfg config.Config) []Node {
	s := cfg.Slack
	detail := notConfigured
	if s.AlertChannel != "" {
		detail = "channel " + s.AlertChannel
	}
	return []Node{
		// The Go agent has Socket Mode only: it refuses to start without an app token.
		{Label: "Slack", Detail: detail, Meta: "bot token " + present(s.BotToken) + ", socket mode (app token " + present(s.AppToken) + ")",
			Configured: s.AlertChannel != "", Icon: ptr("chat"), Children: []Store{}},
		{Label: "Alertmanager", Detail: "POST /alert on :" + strconv.Itoa(cfg.Port), Meta: "webhook token " + present(cfg.AlertWebhookToken),
			Configured: true, Icon: ptr("bell"), Children: []Store{}},
	}
}

// usesWorker: a private-llm backend (single or in the router) or GitOps in worker mode sends work to the
// llm-worker. The same test the agent's wiring makes before it builds the SQS dispatcher.
func usesWorker(cfg config.Config, routes *llm.Registry) bool {
	if cfg.LLM.Provider == llm.KindPrivate || (cfg.Gitops.Enabled && cfg.Gitops.Mode != "in-process") {
		return true
	}
	if routes != nil {
		for _, b := range routes.Backends {
			if b.Kind == llm.KindPrivate {
				return true
			}
		}
	}
	return false
}

func outbound(cfg config.Config, routes *llm.Registry) []Node {
	db, mem, q := cfg.Incidents.DB, cfg.Memory, cfg.LLM.SQS
	pg, redis := notConfigured, "in-memory (no Redis)"
	if cfg.Incidents.Enabled {
		pg = db.Host + ":" + strconv.Itoa(db.Port) + "/" + db.Name
	}
	if mem.Backend == "redis" {
		redis = mem.RedisHost + ":" + strconv.Itoa(mem.RedisPort) + " db " + strconv.Itoa(mem.RedisDB)
	}
	// The tables and key namespaces are listed even when the dependency is not configured: they are what this
	// agent would write, and "where does an incident go" deserves an answer either way.
	return []Node{
		{Label: "Postgres (incident memory)", Detail: pg, Meta: "ssl " + db.SSLMode, Configured: cfg.Incidents.Enabled, Icon: ptr("db"), Children: PostgresTables()},
		{Label: "Redis (conversation memory)", Detail: redis, Meta: "tls " + onOff(mem.RedisTLS), Configured: mem.Backend == "redis", Icon: ptr("cache"), Children: RedisKeys()},
		{ID: ptr(workerID), Label: "llm-worker (SQS)", Detail: q.RequestQueue + " -> " + q.ResponseQueue, Meta: "region " + q.Region + ", timeout " + secs(q.Timeout) + "s",
			Configured: usesWorker(cfg, routes), Icon: ptr("queue"), Children: []Store{
				{Label: q.RequestQueue, Detail: "requests out — messages, tools, system prompt"},
				{ID: ptr(sqsResponseID), Label: q.ResponseQueue, Detail: "responses in — shared with the GitOps path, routed by requestId"},
			}},
		gitops(cfg),
		// Last on purpose: its tool families hang off it in a cluster of their own, and only the bottom node of
		// the column has a clear run downward.
		mcp(cfg),
	}
}

func gitops(cfg config.Config) Node {
	g := cfg.Gitops
	if g.Mode == "in-process" { // the Go agent's own mode: no queue, so nothing to draw
		detail := notConfigured
		if g.Enabled {
			detail = "in-process, no queue"
		}
		return Node{Label: "GitOps remediation (in-process)", Detail: detail, Meta: "timeout " + secs(g.Timeout) + "s", Configured: g.Enabled, Icon: ptr("queue"), Children: []Store{}}
	}
	detail := notConfigured
	if g.Enabled {
		detail = g.RequestQueue
	}
	// A SECOND request queue and the SAME response queue.
	return Node{Label: "GitOps remediation (SQS)", Detail: detail, Meta: "timeout " + secs(g.Timeout) + "s", Configured: g.Enabled, Icon: ptr("queue"), Children: []Store{
		{Label: g.RequestQueue, Detail: "PR requests out — dry_run, open_pr"},
		{ID: ptr(sqsResponseID), Label: cfg.LLM.SQS.ResponseQueue, Detail: "responses in — the same queue the LLM path uses"},
	}}
}

// mcp shows the transport, the redacted URL and the token's presence. Never the stdio command or its args:
// they are operator-composed with no redaction available, and a credential passed as an argument is ordinary.
func mcp(cfg config.Config) Node {
	m := cfg.MCP
	n := Node{ID: ptr(mcpID), Label: "devops-mcp-server", Detail: "stdio", Meta: "stdio", Configured: true, Icon: ptr("plug"), Children: []Store{}}
	if m.Transport == "http" {
		n.Detail, n.Meta = Redact(m.HTTPURL), "http, auth token "+present(m.AuthToken)
	}
	return n
}

// activeClient is the one client of a provider that has no registry to list it in; the router's answer is Backends.
func activeClient(cfg config.Config) *Node {
	l := cfg.LLM
	switch l.Provider {
	case llm.KindClaude:
		return &Node{Label: "LLM backend (claude)", Detail: l.ClaudeModel, Meta: "api key " + present(l.ClaudeAPIKey), Configured: l.ClaudeAPIKey != "", Children: []Store{}}
	case llm.KindOpenAI:
		return &Node{Label: "LLM backend (openai-compatible)", Detail: l.OpenAIModel + " @ " + Redact(l.OpenAIBaseURL), Meta: "api key " + present(l.OpenAIAPIKey),
			Configured: l.OpenAIBaseURL != "", Children: []Store{}}
	case llm.KindPrivate:
		return &Node{Label: "LLM backend (private-llm)", Detail: viaWorker, Meta: "queue " + l.SQS.RequestQueue, Configured: true, Children: []Store{}}
	}
	return nil
}

func backend(b llm.Spec, r *llm.Registry) BackendNode {
	n := BackendNode{Name: b.Name, Kind: b.Kind, Model: b.Model, Endpoint: viaWorker, Route: "unrouted", ViaWorker: b.Kind == llm.KindPrivate}
	if n.Model == "" {
		n.Model = "—"
	}
	if !n.ViaWorker {
		n.Endpoint = Redact(b.BaseURL)
	}
	switch {
	case slices.Contains(r.Heavy, b.Name):
		n.Route = "heavy"
	case slices.Contains(r.Light, b.Name):
		n.Route = "light"
	}
	return n
}
