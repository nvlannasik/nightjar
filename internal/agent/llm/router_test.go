package llm

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/llm/backend"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

type calls struct {
	mu sync.Mutex
	l  []string
}

func (c *calls) add(n string) { c.mu.Lock(); c.l = append(c.l, n); c.mu.Unlock() }
func (c *calls) get() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.l)
}
func (c *calls) reset() { c.mu.Lock(); c.l = nil; c.mu.Unlock() }

type fake struct {
	name string
	log  *calls
	fn   func(n int, msgs []wire.Message) (wire.Response, error) // n: this backend's call number, 1-based
	n    int
	mu   sync.Mutex
}

func (f *fake) Chat(_ context.Context, msgs []wire.Message, _ []wire.ToolDefinition, _ string) (wire.Response, error) {
	f.mu.Lock()
	f.n++
	n := f.n
	f.mu.Unlock()
	f.log.add(f.name)
	return f.fn(n, msgs)
}
func (*fake) MaxTokens() int { return 0 }
func (*fake) Model() string  { return "" }

func answer(text string) wire.Response {
	return wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: text}}, StopReason: "end_turn"}
}

func toolRound() wire.Response {
	return wire.Response{Content: []wire.ContentBlock{{Type: "tool_use", ID: "t1", Name: "k8s_list_pods"}}, StopReason: "tool_use"}
}

func says(c *calls, name string, res wire.Response) *fake {
	return &fake{name: name, log: c, fn: func(int, []wire.Message) (wire.Response, error) { return res, nil }}
}

func throws(c *calls, name, msg string) *fake {
	return &fake{name: name, log: c, fn: func(int, []wire.Message) (wire.Response, error) { return wire.Response{}, errors.New(msg) }}
}

// seq answers with each response in turn, then the last one for ever.
func seq(c *calls, name string, rs ...wire.Response) *fake {
	return &fake{name: name, log: c, fn: func(n int, _ []wire.Message) (wire.Response, error) { return rs[min(n, len(rs))-1], nil }}
}

func text(r Response) string { return r.Content[0].Text }

func router(t *testing.T, bs map[string]backend.Backend, heavy, light []string, models map[string]string, h *Health, descend string) *Router {
	t.Helper()
	r, err := NewRouter(bs, heavy, light, models, h, descend)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// build: light1 (light), heavy1 (heavy), optionally heavy2.
func build(t *testing.T, light, heavy backend.Backend, heavy2 backend.Backend) *Router {
	bs := map[string]backend.Backend{"light1": light, "heavy1": heavy}
	chain := []string{"heavy1"}
	if heavy2 != nil {
		bs["heavy2"] = heavy2
		chain = append(chain, "heavy2")
	}
	return router(t, bs, chain, []string{"light1"}, nil, NewHealth(0, 0, time.Now), "")
}

func lightCtx() context.Context { return WithRoute(context.Background(), RouteLight) }

func chat(t *testing.T, r *Router, ctx context.Context, tools ...wire.ToolDefinition) Response {
	t.Helper()
	res, err := r.Chat(ctx, nil, tools, "sys")
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func wantCalls(t *testing.T, c *calls, want ...string) {
	t.Helper()
	if got := c.get(); !slices.Equal(got, want) {
		t.Fatalf("calls %v, want %v", got, want)
	}
}

func tool(name string) wire.ToolDefinition { return wire.ToolDefinition{Name: name} }

func TestNoRouteContextUsesHeavy(t *testing.T) {
	c := &calls{}
	res := chat(t, build(t, says(c, "light1", answer("L")), says(c, "heavy1", answer("H")), nil), context.Background())
	wantCalls(t, c, "heavy1")
	if text(res) != "H" {
		t.Fatal(text(res))
	}
}

func TestLightRouteUsesLight(t *testing.T) {
	c := &calls{}
	res := chat(t, build(t, says(c, "light1", answer("L")), says(c, "heavy1", answer("H")), nil), lightCtx())
	wantCalls(t, c, "light1")
	if text(res) != "L" {
		t.Fatal(text(res))
	}
}

func TestResponseCarriesAnsweringBackendsModel(t *testing.T) {
	c := &calls{}
	bs := map[string]backend.Backend{"light1": says(c, "light1", answer("L")), "heavy1": says(c, "heavy1", answer("H"))}
	r := router(t, bs, []string{"heavy1"}, []string{"light1"}, map[string]string{"light1": "light-model", "heavy1": "heavy-model"}, NewHealth(0, 0, time.Now), "")
	h := chat(t, r, context.Background())
	if h.Backend != "heavy1" || h.Model != "heavy-model" || h.Route != "heavy" {
		t.Fatalf("%+v", h)
	}
	l := chat(t, r, lightCtx())
	if l.Backend != "light1" || l.Model != "light-model" || l.Route != "light" || l.Descended != "" {
		t.Fatalf("%+v", l)
	}
}

func TestThrowingLightFallsUpToHeavy(t *testing.T) {
	c := &calls{}
	res := chat(t, build(t, throws(c, "light1", "backend down"), says(c, "heavy1", answer("H")), nil), lightCtx())
	wantCalls(t, c, "light1", "heavy1")
	if text(res) != "H" {
		t.Fatal(text(res))
	}
}

func TestThrowingHeavyNeverFallsDown(t *testing.T) {
	c := &calls{}
	_, err := build(t, says(c, "light1", answer("L")), throws(c, "heavy1", "backend down"), nil).Chat(context.Background(), nil, nil, "sys")
	if err == nil || !strings.Contains(err.Error(), "all LLM backends failed") {
		t.Fatal(err)
	}
	wantCalls(t, c, "heavy1")
}

func TestEmptyResponseFallsUp(t *testing.T) {
	c := &calls{}
	empty := wire.Response{StopReason: "end_turn"}
	res := chat(t, build(t, says(c, "light1", empty), says(c, "heavy1", answer("H")), nil), lightCtx())
	wantCalls(t, c, "light1", "heavy1")
	if text(res) != "H" {
		t.Fatal(text(res))
	}
}

func TestToolRoundWithNoTextIsNotAFailure(t *testing.T) {
	c := &calls{}
	res := chat(t, build(t, says(c, "light1", toolRound()), says(c, "heavy1", answer("H")), nil), lightCtx())
	wantCalls(t, c, "light1")
	if res.StopReason != "tool_use" {
		t.Fatal(res.StopReason)
	}
}

func TestSerializedBlocksFallUp(t *testing.T) {
	c := &calls{}
	junk := answer(`[{"type":"tool_use","name":"k8s_list_pods"}]`)
	res := chat(t, build(t, says(c, "light1", junk), says(c, "heavy1", answer("H")), nil), lightCtx())
	wantCalls(t, c, "light1", "heavy1")
	if text(res) != "H" {
		t.Fatal(text(res))
	}
}

func TestToolNameOnlyFallsUp(t *testing.T) {
	c := &calls{}
	tools := tool("k8s_find_unused_resources")
	res := chat(t, build(t, says(c, "light1", answer("`k8s_find_unused_resources`")), says(c, "heavy1", answer("H")), nil), lightCtx(), tools)
	wantCalls(t, c, "light1", "heavy1")
	if text(res) != "H" {
		t.Fatal(text(res))
	}
}

const malformedCalls = `{"tool_calls":[{"id":"call_00_1","name":"prometheus_query","args":{"query":"up"}},` +
	`{"id":"call_00_2","name":"loki_query_range","args":{"query":"{app=\"x\"}","limit":10"}}]}`

func TestToolCallsAsTextFallUp(t *testing.T) {
	for _, in := range []string{malformedCalls, "```json\n" + malformedCalls + "\n```"} {
		c := &calls{}
		chat(t, build(t, says(c, "light1", answer(in)), says(c, "heavy1", answer("H")), nil), lightCtx())
		wantCalls(t, c, "light1", "heavy1")
	}
}

func TestProseAboutToolCallsIsNotAFailure(t *testing.T) {
	c := &calls{}
	chat(t, build(t, says(c, "light1", answer("The backend returned `{\"tool_calls\": []}` in its text, so nothing ran.")), says(c, "heavy1", answer("H")), nil), lightCtx())
	wantCalls(t, c, "light1")
}

func TestSentenceMentioningToolIsNotAFailure(t *testing.T) {
	c := &calls{}
	res := chat(t, build(t, says(c, "light1", answer("Nothing unused — `k8s_find_unused_resources` came back empty.")), says(c, "heavy1", answer("H")), nil), lightCtx(), tool("k8s_find_unused_resources"))
	wantCalls(t, c, "light1")
	if !strings.HasPrefix(text(res), "Nothing unused") {
		t.Fatal(text(res))
	}
}

func TestBareUnregisteredWordIsLeftAlone(t *testing.T) {
	c := &calls{}
	res := chat(t, build(t, says(c, "light1", answer("ok")), says(c, "heavy1", answer("H")), nil), lightCtx(), tool("k8s_list_pods"))
	wantCalls(t, c, "light1")
	if text(res) != "ok" {
		t.Fatal(text(res))
	}
}

func TestEscalationIsSticky(t *testing.T) {
	c := &calls{}
	r := build(t, throws(c, "light1", "backend down"), says(c, "heavy1", answer("H")), nil)
	ctx := lightCtx()
	chat(t, r, ctx)
	chat(t, r, ctx)
	wantCalls(t, c, "light1", "heavy1", "heavy1")
}

func TestLateralFailoverInsideHeavy(t *testing.T) {
	c := &calls{}
	res := chat(t, build(t, says(c, "light1", answer("L")), throws(c, "heavy1", "backend down"), says(c, "heavy2", answer("H2"))), context.Background())
	wantCalls(t, c, "heavy1", "heavy2")
	if text(res) != "H2" {
		t.Fatal(text(res))
	}
}

func TestExhaustedChainNamesEveryBackendAndSetsCause(t *testing.T) {
	c := &calls{}
	_, err := build(t, throws(c, "light1", "backend down"), throws(c, "heavy1", "backend down"), nil).Chat(lightCtx(), nil, nil, "sys")
	var all *AllBackendsFailedError
	if !errors.As(err, &all) || !strings.Contains(err.Error(), "light1") || !strings.Contains(err.Error(), "heavy1") {
		t.Fatal(err)
	}
	if all.Cause == nil || !strings.Contains(all.Cause.Error(), "backend down") || all.Route != "light" {
		t.Fatalf("%+v", all)
	}
}

func TestNewRouterRejectsBadChains(t *testing.T) {
	if _, err := NewRouter(map[string]backend.Backend{}, []string{"ghost"}, nil, nil, nil, ""); err == nil || !strings.Contains(err.Error(), `unknown backend "ghost"`) {
		t.Fatal(err)
	}
	bs := map[string]backend.Backend{"a": says(&calls{}, "a", answer("A"))}
	if _, err := NewRouter(bs, nil, []string{"a"}, nil, nil, ""); err == nil || !strings.Contains(err.Error(), "heavy") {
		t.Fatal(err)
	}
	if _, err := NewRouter(bs, []string{"a"}, nil, nil, nil, "sometimes"); err == nil {
		t.Fatal("descend accepted junk")
	}
}

func TestHeavyRouteNeverTouchesLight(t *testing.T) {
	c := &calls{}
	res := chat(t, build(t, says(c, "light1", answer("L")), says(c, "heavy1", answer("H")), nil), WithRoute(context.Background(), RouteHeavy))
	wantCalls(t, c, "heavy1")
	if text(res) != "H" {
		t.Fatal(text(res))
	}
}

// TestEscalationDoesNotLeakIntoConcurrentFlow ports the interleaved TS case: A escalates, then B
// must still start at its light backend.
func TestEscalationDoesNotLeakIntoConcurrentFlow(t *testing.T) {
	c, sink := &calls{}, &calls{}
	flow := func(m []wire.Message) string { return m[0].Content.Text }
	light := &fake{name: "x", log: sink, fn: func(_ int, m []wire.Message) (wire.Response, error) {
		c.add("light:" + flow(m))
		if flow(m) == "A" {
			return wire.Response{}, errors.New("light down for A")
		}
		return answer("L-" + flow(m)), nil
	}}
	heavy := &fake{name: "x", log: sink, fn: func(_ int, m []wire.Message) (wire.Response, error) {
		c.add("heavy:" + flow(m))
		return answer("H-" + flow(m)), nil
	}}
	r := router(t, map[string]backend.Backend{"light1": light, "heavy1": heavy}, []string{"heavy1"}, []string{"light1"}, nil, NewHealth(0, 0, time.Now), "")
	say := func(ctx context.Context, f string) {
		if _, err := r.Chat(ctx, []wire.Message{{Role: "user", Content: wire.Content{Text: f}}}, nil, "sys"); err != nil {
			t.Error(err)
		}
	}
	aEsc, bStarted := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		ctx := lightCtx()
		say(ctx, "A") // light fails -> heavy; escalated for THIS context only
		close(aEsc)
		<-bStarted
		say(ctx, "A") // sticky: straight to heavy
	}()
	go func() {
		defer wg.Done()
		ctx := lightCtx()
		<-aEsc
		say(ctx, "B")
		close(bStarted)
		say(ctx, "B") // must STILL try light
	}()
	wg.Wait()
	var a, b []string
	for _, x := range c.get() {
		if strings.HasSuffix(x, ":A") {
			a = append(a, x)
		} else {
			b = append(b, x)
		}
	}
	if !slices.Equal(a, []string{"light:A", "heavy:A", "heavy:A"}) || !slices.Equal(b, []string{"light:B", "light:B"}) {
		t.Fatalf("A=%v B=%v", a, b)
	}
}
