package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api"
	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/pkg/db/dbtest"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

type listingTools struct{ boundTools }

func (listingTools) ListTools(context.Context) ([]wire.ToolDefinition, error) {
	return []wire.ToolDefinition{{Name: "k8s_list_pods"}}, nil
}

// What the pages read is set where the agent builds the API, before the MCP client and the model cache exist:
// each of the five inputs is checked here, so dropping one leaves a test red.
func TestTopologyDepsAreWiredAndLookedUpWhenAsked(t *testing.T) {
	bad := func(k string) string {
		return map[string]string{"LLM_BACKEND_1_NAME": "a", "LLM_BACKEND_1_KIND": "nonsense"}[k]
	}
	a := &Agent{cfg: config.Config{Slack: config.Slack{AlertChannel: "C-X"}, LLM: config.LLM{Provider: "router"}}, ext: External{Getenv: bad}}
	var d api.Deps
	a.topologyDeps(&d)
	if d.Config.Slack.AlertChannel != "C-X" {
		t.Error("Config is not wired")
	}
	if d.RoutesErr == nil || d.Routes != nil {
		t.Errorf("RoutesErr %v Routes %v: a registry that cannot be read must say why", d.RoutesErr, d.Routes)
	}
	good := func(k string) string {
		return map[string]string{"LLM_BACKEND_1_NAME": "a", "LLM_BACKEND_1_KIND": "private-llm", "LLM_ROUTE_HEAVY": "a"}[k]
	}
	a.ext.Getenv = good
	a.topologyDeps(&d)
	if d.RoutesErr != nil || d.Routes == nil || len(d.Routes.Backends) != 1 {
		t.Errorf("Routes %+v err %v", d.Routes, d.RoutesErr)
	}

	// before MCP is connected, and before the model cache is built, each answers "not yet"
	if d.LocalTools == nil || d.Model == nil {
		t.Fatal("LocalTools or Model is not wired")
	}
	if _, err := d.LocalTools(t.Context()); err == nil {
		t.Error("tools before MCP is connected must be an error")
	}
	if m := d.Model(t.Context(), "", ""); m != nil {
		t.Errorf("model before the cache: %+v", m)
	}
	a.tools = listingTools{}
	a.reg = cluster.Registry{}
	if ts, err := d.LocalTools(t.Context()); err != nil || len(ts) != 1 {
		t.Errorf("tools after: %v %v", ts, err)
	}
	built := make(chan struct{}, 1)
	a.models = onboarding.NewClusterModelCache(func(context.Context, string, string) *onboarding.ClusterModel {
		built <- struct{}{}
		return &onboarding.ClusterModel{Unknowns: []string{"x"}}
	}, 0, nil)
	if m := d.Model(t.Context(), "", ""); m != nil {
		t.Errorf("a cold cache never waits: %+v", m)
	}
	<-built
	deadline := time.Now().Add(3 * time.Second)
	for d.Model(t.Context(), "", "") == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if m := d.Model(t.Context(), "", ""); m == nil || m.Unknowns[0] != "x" {
		t.Errorf("model from the shared cache: %+v", m)
	}
}

// The same, through the built agent and its HTTP handler: the page's answers carry the configuration, the
// router's backends, the MCP server's tools and a model from the cache the Slack tour uses.
func TestTopologyAndModelThroughTheBuiltAgent(t *testing.T) {
	srv := fakeMCPAnswering(t, map[string]string{
		"k8s_list_pods":         "[]",
		"k8s_cluster_inventory": `{"scanned":{"namespaces":0,"complete":true},"namespaces":[]}`,
	})
	over := dbEnv(dbtest.NewDB(t))
	over["NIGHTJAR_ADMIN_USERNAME"], over["NIGHTJAR_ADMIN_PASSWORD"] = "root", "a-long-enough-password"
	over["LLM_PROVIDER"], over["LLM_ROUTE_HEAVY"] = "router", "a"
	over["LLM_BACKEND_1_NAME"], over["LLM_BACKEND_1_KIND"], over["LLM_BACKEND_1_MODEL"] = "a", "openai-compatible", "m"
	over["LLM_BACKEND_1_KEY"], over["LLM_BACKEND_1_BASE_URL"] = "k", "http://127.0.0.1:"+closedPort(t)+"/v1"
	a := build(t, env(t, srv.URL, over), external(&slackx.Fake{}))

	login := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"root","password":"a-long-enough-password"}`))
	req.Header.Set("Content-Type", "application/json")
	a.Handler().ServeHTTP(login, req)
	if login.Code != 200 || len(login.Result().Cookies()) == 0 {
		t.Fatalf("login: %d %s", login.Code, login.Body)
	}
	get := func(path string) (int, string) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1"+path, nil)
		r.AddCookie(login.Result().Cookies()[0])
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}

	code, body := get("/topology")
	var top gen.Topology
	if err := json.Unmarshal([]byte(body), &top); err != nil || code != 200 {
		t.Fatalf("%d %s %v", code, body, err)
	}
	if top.Inbound[0].Detail != "channel C-ALERTS" || top.Provider != "router" || len(top.Backends) != 1 || top.Backends[0].Name != "a" || top.RegistryError != nil || top.ToolsError != nil {
		t.Errorf("config and registry: %s", body)
	}
	var tools []string
	for _, c := range top.Capabilities {
		for _, tl := range c.Tools {
			tools = append(tools, tl.Name)
		}
	}
	if !strings.Contains(strings.Join(tools, " "), "k8s_cluster_inventory") {
		t.Errorf("the MCP server's tools: %v", tools)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		code, body = get("/clusters/local/model")
		if code != 200 {
			t.Fatalf("%d %s", code, body)
		}
		if !strings.Contains(body, `"model":null`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no model from the shared cache: %s", body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The agent pages are wired to the built agent's own skills, history, people and decisions: with any of
	// them left out of the API's dependencies these answer 503 or empty.
	if code, body := get("/agent/context"); code != 200 || !strings.Contains(body, `"rca-format"`) {
		t.Errorf("context: %d %s", code, body)
	}
	if code, body := get("/bench/history"); code != 200 || strings.Contains(body, `"runs":[]`) {
		t.Errorf("bench: %d %.200s", code, body)
	}
	if code, body := get("/people"); code != 200 || !strings.Contains(body, `"members":[]`) {
		t.Errorf("people: %d %s", code, body)
	}
	if code, body := get("/clusters/local/inventory"); code != 200 || !strings.Contains(body, `"namespaces":[]`) {
		t.Errorf("inventory: %d %s", code, body)
	}
}
