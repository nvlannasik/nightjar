package topology

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
)

// wired is an agent with everything on, as the TS tests' "fully wired" one.
func wired() config.Config {
	return config.Config{
		Port:              3000,
		Slack:             config.Slack{BotToken: "xoxb-s", AppToken: "xapp-s", AlertChannel: "C0TEST"},
		AlertWebhookToken: "hook-s",
		LLM:               config.LLM{Provider: "router", SQS: config.LLMSQS{Region: "eu-test-1", RequestQueue: "llm-req.fifo", ResponseQueue: "llm-resp.fifo", Timeout: 90 * time.Second}},
		Gitops:            config.Gitops{Enabled: true, Mode: "worker", RequestQueue: "git-req.fifo", Timeout: 120 * time.Second},
		MCP:               config.MCP{Transport: "http", HTTPURL: "http://mcp.tools:3000/mcp", AuthToken: "mcp-s"},
		Memory:            config.Memory{Backend: "redis", RedisHost: "cache.tools", RedisPort: 6379, RedisDB: 2, RedisTLS: true},
		Incidents:         config.Incidents{Enabled: true, DB: config.DB{Host: "pg.tools", Port: 5432, Name: "agent", SSLMode: "require", Password: "db-s"}},
	}
}

func routerOf() *llm.Registry {
	return &llm.Registry{Backends: []llm.Spec{
		{Name: "sonnet", Kind: llm.KindClaude, Model: "claude-x", BaseURL: "https://user:pw@api.test/v1?k=1", APIKey: "k1"},
		{Name: "qwen", Kind: llm.KindPrivate, RequestQueue: "own.fifo"},
		{Name: "spare", Kind: llm.KindOpenAI},
	}, Heavy: []string{"sonnet"}, Light: []string{"qwen"}}
}

func node(t *testing.T, ns []Node, label string) Node {
	t.Helper()
	for _, n := range ns {
		if strings.Contains(strings.ToLower(n.Label), label) {
			return n
		}
	}
	t.Fatalf("no node like %q in %+v", label, ns)
	return Node{}
}

// The one fact the page exists to make obvious: under the router only private-llm traverses SQS.
func TestBackendsCarryTheirRouteAndWhetherTheyGoViaTheWorker(t *testing.T) {
	top := Build(wired(), routerOf(), nil, nil)
	if top.Provider != "router" || len(top.Backends) != 3 || top.ActiveClient != nil {
		t.Fatalf("%+v", top)
	}
	b := top.Backends
	if !slices.Equal(b[0].Route, []gen.TopologyBackendRoute{gen.Heavy}) || b[0].ViaWorker || b[0].Endpoint != "https://api.test/v1" || b[0].Model != "claude-x" {
		t.Errorf("sonnet: %+v", b[0])
	}
	if !slices.Equal(b[1].Route, []gen.TopologyBackendRoute{gen.Light}) || !b[1].ViaWorker || b[1].Endpoint != "via llm-worker (SQS)" || b[1].Model != "—" {
		t.Errorf("qwen: %+v", b[1])
	}
	if len(b[2].Route) != 0 || b[2].Endpoint != "not configured" {
		t.Errorf("spare: %+v", b[2])
	}
}

func TestARegistryThatCannotBeParsedIsSaid(t *testing.T) {
	top := Build(wired(), nil, errors.New("LLM_BACKEND_1_KIND must be one of x"), nil)
	if top.RegistryError == nil || *top.RegistryError != "LLM_BACKEND_1_KIND must be one of x" || len(top.Backends) != 0 {
		t.Fatalf("%+v", top)
	}
}

func TestEveryDependencyIsPresentConfiguredOrNot(t *testing.T) {
	for name, cfg := range map[string]config.Config{"wired": wired(), "empty": {}} {
		top := Build(cfg, nil, nil, nil)
		var labels []string
		for _, n := range append(append([]Node{}, top.Inbound...), top.Outbound...) {
			labels = append(labels, strings.ToLower(n.Label))
			if n.Detail == "" || n.Meta == "" {
				t.Errorf("%s: %q has no detail or meta", name, n.Label)
			}
		}
		joined := strings.Join(labels, " ")
		for _, want := range []string{"slack", "alertmanager", "mcp", "postgres", "redis", "llm-worker", "gitops"} {
			if !strings.Contains(joined, want) {
				t.Errorf("%s: %s is missing from %s", name, want, joined)
			}
		}
	}
}

func TestSecretsAreReportedAsPresence(t *testing.T) {
	top := Build(wired(), nil, nil, nil)
	if m := node(t, top.Outbound, "mcp").Meta; m != "http, auth token set" {
		t.Errorf("mcp meta: %q", m)
	}
	if m := node(t, top.Inbound, "slack").Meta; !strings.Contains(m, "bot token set") || !strings.Contains(m, "app token set") {
		t.Errorf("slack meta: %q", m)
	}
	c := wired()
	c.MCP.AuthToken, c.Slack.BotToken = "  ", ""
	top = Build(c, nil, nil, nil)
	if m := node(t, top.Outbound, "mcp").Meta; m != "http, auth token not set" {
		t.Errorf("blank token: %q", m)
	}
	if m := node(t, top.Inbound, "slack").Meta; !strings.Contains(m, "bot token not set") {
		t.Errorf("slack meta: %q", m)
	}
}

// The command line of a stdio server is free text with no redaction available: transport only.
func TestStdioShowsTheTransportNeverTheCommandLine(t *testing.T) {
	c := wired()
	c.MCP = config.MCP{Transport: "stdio", StdioCommand: "run-mcp.js", StdioArgs: []string{"--api-key", "SENTINEL-arg"}}
	top := Build(c, nil, nil, nil)
	n := node(t, top.Outbound, "mcp")
	if n.Detail != "stdio" || n.Meta != "stdio" || n.Id == nil || *n.Id != "devops-mcp-server" {
		t.Fatalf("%+v", n)
	}
	js, _ := json.Marshal(top)
	for _, s := range []string{"SENTINEL-arg", "run-mcp.js"} {
		if strings.Contains(string(js), s) {
			t.Errorf("%s leaked", s)
		}
	}
}

func TestActiveClientOfTheSingleBackendProviders(t *testing.T) {
	c := wired()
	c.LLM.Provider, c.LLM.OpenAIModel, c.LLM.OpenAIBaseURL, c.LLM.OpenAIAPIKey = "openai-compatible", "qwen-max", "https://u:SENTINEL@gw.test/v1", "k"
	a := Build(c, nil, nil, nil).ActiveClient
	if a == nil || a.Label != "LLM backend (openai-compatible)" || a.Detail != "qwen-max @ https://gw.test/v1" || a.Meta != "api key set" || !a.Configured {
		t.Fatalf("%+v", a)
	}
	c.LLM.Provider, c.LLM.ClaudeModel, c.LLM.ClaudeAPIKey = "claude", "claude-x", ""
	a = Build(c, nil, nil, nil).ActiveClient
	if a == nil || a.Detail != "claude-x" || a.Meta != "api key not set" || a.Configured {
		t.Fatalf("claude: %+v", a)
	}
	c.LLM.Provider = "private-llm"
	a = Build(c, nil, nil, nil).ActiveClient
	if a == nil || a.Detail != "via llm-worker (SQS)" || a.Meta != "queue llm-req.fifo" {
		t.Fatalf("private-llm: %+v", a)
	}
}

// The worker is wired only when something sends it work; the map's private-llm backends hang off it.
func TestTheWorkerIsConfiguredOnlyWhenSomethingUsesIt(t *testing.T) {
	c := wired()
	c.Gitops.Mode = "in-process"
	if n := node(t, Build(c, routerOf(), nil, nil).Outbound, "llm-worker"); !n.Configured || *n.Id != "llm-worker" {
		t.Errorf("a private-llm backend uses it: %+v", n)
	}
	only := &llm.Registry{Backends: []llm.Spec{{Name: "s", Kind: llm.KindClaude, Model: "m", APIKey: "k"}}, Heavy: []string{"s"}}
	if n := node(t, Build(c, only, nil, nil).Outbound, "llm-worker"); n.Configured {
		t.Errorf("nothing uses it: %+v", n)
	}
	c.Gitops.Mode = "worker"
	if n := node(t, Build(c, only, nil, nil).Outbound, "llm-worker"); !n.Configured {
		t.Errorf("gitops in worker mode uses it: %+v", n)
	}
}

// Both SQS paths read replies off ONE response queue, which is why the map draws one node with two edges.
func TestTheResponseQueueIsOneSharedNode(t *testing.T) {
	top := Build(wired(), routerOf(), nil, nil)
	for _, label := range []string{"llm-worker", "gitops"} {
		var shared *Store
		for _, ch := range node(t, top.Outbound, label).Children {
			if ch.Id != nil {
				shared = &ch
			}
		}
		if shared == nil || *shared.Id != "sqs-response" || shared.Label != "llm-resp.fifo" {
			t.Errorf("%s: shared child %+v", label, shared)
		}
	}
}

// Where the Go agent differs from TS: GitOps can run in this process, with no queue to draw.
func TestGitopsInProcessHasNoQueue(t *testing.T) {
	c := wired()
	c.Gitops.Mode = "in-process"
	n := node(t, Build(c, nil, nil, nil).Outbound, "gitops")
	if n.Label != "GitOps remediation (in-process)" || n.Detail != "in-process, no queue" || len(n.Children) != 0 || !n.Configured {
		t.Fatalf("%+v", n)
	}
	c.Gitops.Enabled = false
	if n := node(t, Build(c, nil, nil, nil).Outbound, "gitops"); n.Detail != "not configured" || n.Configured {
		t.Fatalf("off: %+v", n)
	}
	// no GitOps path reads the response queue, so it is not said to be shared with one
	c.Gitops.Enabled = true
	for _, ch := range node(t, Build(c, nil, nil, nil).Outbound, "llm-worker").Children {
		if ch.Id != nil && strings.Contains(ch.Detail, "GitOps") {
			t.Errorf("in-process: %q", ch.Detail)
		}
	}
	n = node(t, Build(wired(), nil, nil, nil).Outbound, "gitops")
	if n.Label != "GitOps remediation (SQS)" || n.Detail != "git-req.fifo" || len(n.Children) != 2 || n.Meta != "timeout 120s" {
		t.Fatalf("worker: %+v", n)
	}
}

func TestRedisIsTheMemoryBackend(t *testing.T) {
	n := node(t, Build(wired(), nil, nil, nil).Outbound, "redis")
	if n.Detail != "cache.tools:6379 db 2" || n.Meta != "tls on" || !n.Configured || len(n.Children) == 0 {
		t.Fatalf("%+v", n)
	}
	c := wired()
	c.Memory.Backend = "inmemory"
	n = node(t, Build(c, nil, nil, nil).Outbound, "redis")
	if n.Detail != "in-memory (no Redis)" || n.Configured || len(n.Children) == 0 {
		t.Fatalf("in-memory keeps listing the keys it would write: %+v", n)
	}
}

func TestPostgresIsConfiguredByDBHost(t *testing.T) {
	n := node(t, Build(wired(), nil, nil, nil).Outbound, "postgres")
	if n.Detail != "pg.tools:5432/agent" || n.Meta != "ssl require" || !n.Configured || len(n.Children) == 0 {
		t.Fatalf("%+v", n)
	}
	c := wired()
	c.Incidents.Enabled = false
	if n := node(t, Build(c, nil, nil, nil).Outbound, "postgres"); n.Detail != "not configured" || n.Configured {
		t.Fatalf("off: %+v", n)
	}
}

func TestSlackIsSocketModeOnly(t *testing.T) {
	n := node(t, Build(wired(), nil, nil, nil).Inbound, "slack")
	if n.Detail != "channel C0TEST" || !strings.Contains(n.Meta, "socket mode") || !n.Configured {
		t.Fatalf("%+v", n)
	}
}

// A list is [], never null: the page maps over all of them.
func TestEmptyListsAreEmptyNotNull(t *testing.T) {
	js, err := json.Marshal(Build(config.Config{}, nil, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"backends":[]`, `"capabilities":[]`, `"active_client":null`, `"registry_error":null`, `"tools_error":null`} {
		if !strings.Contains(string(js), want) {
			t.Errorf("missing %s in %s", want, js)
		}
	}
	if strings.Contains(string(js), `"children":null`) || strings.Contains(string(js), `"inbound":null`) {
		t.Errorf("a null list in %s", js)
	}
}

func TestToolsBecomeCapabilities(t *testing.T) {
	top := Build(wired(), nil, nil, nil)
	if top.Capabilities == nil || len(top.Capabilities) != 0 {
		t.Fatalf("%#v", top.Capabilities)
	}
	top = Build(wired(), nil, nil, nilTools(tool("k8s_list_pods", ""), tool("k8s_get_logs", ""), tool("loki_query", "")))
	if len(top.Capabilities) != 2 || top.Capabilities[0].Name != "k8s" {
		t.Fatalf("%+v", top.Capabilities)
	}
}

// Live: heavy = glm-octa + nvidia-openrouter, light = private-llm-agus + nvidia-openrouter, and each private
// backend reads its own request queue.
func TestABackendInBothLanesListsBothAndEachPrivateBackendsQueueIsListed(t *testing.T) {
	r := &llm.Registry{Backends: []llm.Spec{
		{Name: "glm-octa", Kind: llm.KindPrivate, RequestQueue: "octa.fifo"},
		{Name: "nvidia-openrouter", Kind: llm.KindOpenAI},
		{Name: "private-llm-agus", Kind: llm.KindPrivate},
	}, Heavy: []string{"glm-octa", "nvidia-openrouter"}, Light: []string{"private-llm-agus", "nvidia-openrouter"}}
	top := Build(wired(), r, nil, nil)
	if got := top.Backends[1].Route; !slices.Equal(got, []gen.TopologyBackendRoute{gen.Heavy, gen.Light}) {
		t.Errorf("both lanes, in lane order: %v", got)
	}
	w := node(t, top.Outbound, "llm-worker")
	var queues []string
	for _, ch := range w.Children {
		queues = append(queues, ch.Label)
	}
	if want := []string{"octa.fifo", "llm-req.fifo", "llm-resp.fifo"}; !slices.Equal(queues, want) {
		t.Errorf("children %v, want %v", queues, want)
	}
	if w.Detail != "octa.fifo, llm-req.fifo -> llm-resp.fifo" {
		t.Errorf("detail %q", w.Detail)
	}
}
