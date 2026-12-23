package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// toolList is the local MCP server's tool list, counted.
type toolList struct {
	mu    sync.Mutex
	n     int
	tools []wire.ToolDefinition
	err   error
	hang  bool
}

func (l *toolList) list(ctx context.Context) ([]wire.ToolDefinition, error) {
	l.mu.Lock()
	l.n++
	hang, err := l.hang, l.err
	l.mu.Unlock()
	if hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return l.tools, err
}

func (l *toolList) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n
}

func topoRig(t *testing.T, l *toolList, cfg config.Config) *rig {
	t.Helper()
	return newRig(t, func(d *Deps) {
		d.Config, d.LocalTools = cfg, l.list
		d.Routes = &llm.Registry{Backends: []llm.Spec{{Name: "sonnet", Kind: llm.KindClaude, Model: "m", BaseURL: "https://u:p@api.test/v1"}}, Heavy: []string{"sonnet"}}
	})
}

func fullConfig() config.Config {
	return config.Config{Port: 3000, Slack: config.Slack{BotToken: "SECRET-bot", AppToken: "SECRET-app", AlertChannel: "C0TEST"}, AlertWebhookToken: "SECRET-hook",
		LLM: config.LLM{Provider: "router", SQS: config.LLMSQS{RequestQueue: "q-req", ResponseQueue: "q-resp"}}, MCP: config.MCP{Transport: "http", HTTPURL: "http://mcp:3000/mcp?token=SECRET-q", AuthToken: "SECRET-mcp"}}
}

func TestTopologyAnswersTheContract(t *testing.T) {
	l := &toolList{tools: []wire.ToolDefinition{{Name: "k8s_list_pods", Description: "List pods."}, {Name: "k8s_restart", Description: "[WRITE] Restart."}}}
	fx := topoRig(t, l, fullConfig())
	code, body := fx.get("/topology")
	if code != 200 {
		t.Fatal(code, body)
	}
	top := sameJSON[gen.Topology](t, body)
	if top.Provider != "router" || len(top.Backends) != 1 || top.Backends[0].Endpoint != "https://api.test/v1" || top.ToolsError != nil {
		t.Errorf("%+v", top)
	}
	if len(top.Capabilities) != 1 || top.Capabilities[0].Name != "k8s" || len(top.Capabilities[0].Tools) != 2 || !top.Capabilities[0].Tools[1].Write {
		t.Errorf("capabilities: %+v", top.Capabilities)
	}
	for _, secret := range []string{"SECRET-bot", "SECRET-app", "SECRET-hook", "SECRET-q", "SECRET-mcp", "u:p@"} {
		if strings.Contains(body, secret) {
			t.Errorf("%s reached the answer", secret)
		}
	}
	if code, _ := fx.getAs("read_only", "/topology"); code != 200 {
		t.Errorf("read_only: %d", code)
	}
}

// A tool list that cannot be read is no capabilities and a reason; the page still answers, and the failure is
// not kept, so the next request reads again.
func TestTopologyWithoutAToolListSaysWhy(t *testing.T) {
	l := &toolList{err: errors.New(`Post "http://mcp:3000/mcp?token=SECRET-q": connection refused`)}
	fx := topoRig(t, l, fullConfig())
	for range 2 {
		code, body := fx.get("/topology")
		top := sameJSON[gen.Topology](t, body)
		if code != 200 || top.ToolsError == nil || !strings.Contains(*top.ToolsError, "connection refused") || len(top.Capabilities) != 0 || top.Capabilities == nil {
			t.Fatalf("%d %s", code, body)
		}
		if strings.Contains(body, "SECRET-q") {
			t.Errorf("the reason carries a URL's query: %s", body)
		}
	}
	if l.count() != 2 {
		t.Errorf("%d reads for two failures", l.count())
	}
}

func TestTopologyWithoutAToolSourceIsNotConnected(t *testing.T) {
	fx := newRig(t, func(d *Deps) { d.Config = fullConfig() })
	_, body := fx.get("/topology")
	top := sameJSON[gen.Topology](t, body)
	if top.ToolsError == nil || !strings.Contains(*top.ToolsError, "MCP is not connected") {
		t.Errorf("%s", body)
	}
}

func TestTheToolListIsKeptForAMinute(t *testing.T) {
	l := &toolList{tools: []wire.ToolDefinition{{Name: "k8s_a"}}}
	fx := topoRig(t, l, fullConfig())
	for range 3 {
		fx.get("/topology")
	}
	if l.count() != 1 {
		t.Errorf("%d reads", l.count())
	}
	fx.now = fx.now.Add(61 * time.Second)
	fx.get("/topology")
	if l.count() != 2 {
		t.Errorf("%d reads after a minute", l.count())
	}
}

// A tool client that does make a round trip must not hold the page: the read is bounded well inside the request's 10 s.
func TestAToolListThatHangsDoesNotHoldTheTopology(t *testing.T) {
	old := toolsWait
	toolsWait = 50 * time.Millisecond
	defer func() { toolsWait = old }()
	fx := topoRig(t, &toolList{hang: true}, fullConfig())
	code, body := fx.get("/topology")
	top := sameJSON[gen.Topology](t, body)
	if code != 200 || top.ToolsError == nil || !strings.Contains(*top.ToolsError, "did not answer") {
		t.Errorf("%d %s", code, body)
	}
}

func TestARegistryErrorIsInTheAnswer(t *testing.T) {
	fx := newRig(t, func(d *Deps) { d.Config, d.RoutesErr = fullConfig(), errors.New("LLM_BACKEND_1_KIND must be one of x") })
	_, body := fx.get("/topology")
	top := sameJSON[gen.Topology](t, body)
	if top.RegistryError == nil || len(top.Backends) != 0 {
		t.Errorf("%s", body)
	}
}
