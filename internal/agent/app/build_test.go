package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	napi "github.com/nvlannasik/nightjar/pkg/aws"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Review Focus 2: a required dependency missing at boot fails Build with a message naming it, or runs
// the fallback TS ran (with TS's log line). Never a panic, never an agent that dies on the first alert.
func TestBuildRefusesHalfWiring(t *testing.T) {
	refusals := []struct {
		name string
		env  map[string]string
		sqs  func(context.Context) (napi.SQSAPI, error)
		ctx  time.Duration // 0 = no deadline
		want string
	}{
		// TS: Bolt's App refuses to start without a token.
		{name: "slack bot token", env: map[string]string{"SLACK_BOT_TOKEN": ""}, want: "SLACK_BOT_TOKEN is not set"},
		// TS fell back to HTTP Mode (Events API on a public URL); the Go agent has Socket Mode only.
		{name: "slack app token", env: map[string]string{"SLACK_APP_TOKEN": ""}, want: "SLACK_APP_TOKEN is not set"},
		// TS: createPool + runMigrations "fails fast if unreachable".
		{name: "postgres unreachable", env: map[string]string{"DB_HOST": "127.0.0.1", "DB_PORT": "@port"}, want: "postgres 127.0.0.1:"},
		// TS: initRedis pings at boot.
		{name: "valkey unreachable", env: map[string]string{"MEMORY_BACKEND": "redis", "REDIS_HOST": "127.0.0.1", "REDIS_PORT": "@port"}, want: "valkey"},
		// TS: MCPClient.connect throws after its retries.
		{name: "mcp unreachable", env: map[string]string{"MCP_HTTP_URL": "http://127.0.0.1:@port/mcp"}, ctx: 300 * time.Millisecond, want: "MCP"},
		{name: "gitops worker without a dispatcher", env: map[string]string{"GITOPS_REMEDIATION_ENABLED": "true"},
			want: "GITOPS_MODE=worker needs the process's SQS dispatcher (SQS_RESPONSE_QUEUE_NAME)"},
		{name: "gitops in-process without a repository", env: map[string]string{"GITOPS_REMEDIATION_ENABLED": "true", "GITOPS_MODE": "in-process"},
			want: "GITOPS_MODE=in-process needs GITOPS_REPO and GITHUB_TOKEN"},
		{name: "private-llm without a dispatcher", env: map[string]string{"LLM_PROVIDER": "private-llm"},
			want: "a private-llm backend needs the SQS dispatcher"},
		{name: "router private-llm backend without a dispatcher", env: map[string]string{"LLM_PROVIDER": "router",
			"LLM_BACKEND_1_NAME": "agus", "LLM_BACKEND_1_KIND": "private-llm", "LLM_ROUTE_HEAVY": "agus"},
			want: `backend "agus": a private-llm backend needs the SQS dispatcher`},
		// TS: entrypoint.sh exits on the same check before node starts.
		{name: "sqs client", env: map[string]string{"LLM_PROVIDER": "private-llm"},
			sqs: func(context.Context) (napi.SQSAPI, error) {
				return nil, errors.New("Required for iam-anywhere: AWS_ROLE_ARN")
			},
			want: "Required for iam-anywhere: AWS_ROLE_ARN"},
		{name: "mcp sqs bridge without a dispatcher", env: map[string]string{"MCP_LOCAL_CLUSTER": "dev", "MCP_SQS_CLUSTERS": "stg=stg-request.fifo"},
			want: `MCP_SQS_CLUSTERS: cluster "stg" needs the SQS dispatcher (MCP_SQS_RESPONSE_QUEUE)`},
		{name: "llm provider", env: map[string]string{"LLM_PROVIDER": "bogus"}, want: `LLM_PROVIDER="bogus" is not a known provider`},
	}
	srv := fakeMCP(t)
	for _, c := range refusals {
		t.Run(c.name, func(t *testing.T) {
			for k, v := range c.env {
				c.env[k] = strings.ReplaceAll(v, "@port", closedPort(t))
			}
			cfg := env(t, srv.URL, c.env)
			ext := external(&slackx.Fake{})
			ext.SQS = c.sqs
			ctx := context.Background()
			if c.ctx > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, c.ctx)
				defer cancel()
			}
			a, err := Build(ctx, cfg, ext)
			if err == nil {
				a.closeClients()
				t.Fatalf("Build succeeded, want a refusal naming %q", c.want)
			}
			if a != nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Build = %v, %v; want nil and an error containing %q", a, err, c.want)
			}
		})
	}

	fallbacks := []struct {
		name  string
		env   map[string]string
		log   string
		check func(*Agent) bool
	}{
		{name: "no postgres", log: "Incident memory: disabled (set DB_HOST to enable)", check: func(a *Agent) bool { return a.pool == nil }},
		{name: "no valkey", log: "Memory backend: in-memory", check: func(a *Agent) bool { return a.cache == nil }},
		{name: "no alert webhook token", env: map[string]string{"ALERT_WEBHOOK_TOKEN": ""}, log: "ALERT_WEBHOOK_TOKEN not set — /alert is UNAUTHENTICATED"},
		{name: "no allowlist", log: "SLACK_ALLOWED_USERS not set"},
		{name: "gitops off needs no dispatcher", check: func(a *Agent) bool { return a.gitops == nil && a.dispatcher == nil }},
		{name: "no vm tokens, no vm tools", check: func(a *Agent) bool {
			defs, _ := a.tools.ListTools(context.Background())
			return !slices.ContainsFunc(defs, func(d wire.ToolDefinition) bool { return strings.HasPrefix(d.Name, "vm_") })
		}},
	}
	for _, c := range fallbacks {
		t.Run(c.name, func(t *testing.T) {
			l := captureLogs(t)
			a := build(t, env(t, srv.URL, c.env), external(&slackx.Fake{}))
			if c.log != "" && !l.has(c.log) {
				t.Errorf("no %q in the boot log", c.log)
			}
			if c.check != nil && !c.check(a) {
				t.Error("the fallback is not what TS ran")
			}
		})
	}
}

// One sqsrpc.Dispatcher on SQS_RESPONSE_QUEUE_NAME serves the private-llm backend AND the GitOps
// client (the MCP bridges have their own, on MCP_SQS_RESPONSE_QUEUE), and the investigation loop and the
// remediator hold the SAME tools: the vm.WithTools-wrapped chain, so an approved VM restart goes
// through the virtual tool the loop offered.
func TestBuildSharesOneDispatcherAndOneToolChain(t *testing.T) {
	srv := fakeMCP(t)
	cfg := env(t, srv.URL, map[string]string{
		"LLM_PROVIDER": "router", "LLM_BACKEND_1_NAME": "agus", "LLM_BACKEND_1_KIND": "private-llm", "LLM_ROUTE_HEAVY": "agus",
		"GITOPS_REMEDIATION_ENABLED": "true", "VM_AGENT_TOKENS": "vm1=secret",
		"MCP_LOCAL_CLUSTER": "dev", "MCP_SQS_CLUSTERS": "stg=stg-request.fifo",
	})
	echo := newEchoSQS()
	made := 0
	ext := external(&slackx.Fake{})
	ext.SQS = func(context.Context) (napi.SQSAPI, error) { made++; return echo, nil }
	a := build(t, cfg, ext)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := a.llm.Chat(ctx, []wire.Message{{Role: "user", Content: wire.Content{Text: "hi"}}}, nil, "system")
	if err != nil || len(res.Content) == 0 || res.Content[0].Text != "ok" {
		t.Fatalf("private-llm chat = %+v, %v", res, err)
	}
	p, err := a.gitops.Do(ctx, sqsgitops.Request{Op: sqsgitops.OpHistory, HelmRelease: &sqsgitops.HelmRef{Name: "web", Namespace: "apps"}, Since: "2026-12-01T00:00:00Z"})
	if err != nil || !p.OK {
		t.Fatalf("gitops history = %+v, %v", p, err)
	}
	if made != 1 {
		t.Errorf("SQS client built %d times, want once", made)
	}
	if a.dispatcher == nil || a.mcpDispatcher == nil || a.dispatcher == a.mcpDispatcher {
		t.Fatalf("dispatchers: llm+gitops %p, mcp bridges %p; want two distinct ones", a.dispatcher, a.mcpDispatcher)
	}
	if n := echo.lookupsOf("llm-response.fifo"); n != 1 {
		t.Errorf("llm-response.fifo resolved %d times: the LLM and GitOps paths do not share one dispatcher", n)
	}
	if n := echo.lookupsOf("devops-mcp-response.fifo"); n != 1 {
		t.Errorf("devops-mcp-response.fifo resolved %d times, want once (the bridge's list_tools)", n)
	}
	for _, q := range []string{"llm-request.fifo", "gitops-request.fifo", "stg-request.fifo"} {
		if !slices.Contains(echo.sentTo(), q) {
			t.Errorf("nothing sent to %s (sent: %v)", q, echo.sentTo())
		}
	}

	if a.loopDeps.MCP != a.tools || a.remediator.Tools != a.tools {
		t.Error("the investigation loop and the remediator do not hold the same tools")
	}
	defs, err := a.tools.ListTools(ctx)
	if err != nil || !slices.ContainsFunc(defs, func(d wire.ToolDefinition) bool { return d.Name == "vm_restart_service" }) {
		t.Errorf("the shared tools are not vm.WithTools-wrapped: %v", err)
	}
}
