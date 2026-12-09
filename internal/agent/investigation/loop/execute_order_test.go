package loop

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/pkg/cache"
)

// TS ran each call's refusal checks and memo claim in call order before any await, so one round always
// produced the same gates in the same order and the repeat notice on the twin that came second.
func TestParallelRoundIsDeterministic(t *testing.T) {
	for n := range 25 {
		prom := map[string]any{"q": "up"}
		r := newRig(t, use(
			toolUse("t1", "k8s_list_pods", map[string]any{"namespace": "X"}),
			toolUse("t2", "k8s_scale", map[string]any{"replicas": 0.0}),
			toolUse("t3", "prometheus_query", prom),
			toolUse("t4", "prometheus_query", prom)), say(finalText))
		r.MCP.Do = func(context.Context, string, map[string]any) (string, error) {
			time.Sleep(time.Millisecond)
			return `{"v":1}`, nil
		}
		if _, err := r.Inv.Investigate(context.Background(), "th", "q", InvestigateOptions{Mode: ModeAlert}); err != nil {
			t.Fatal(err)
		}
		var gates []string
		for _, g := range r.Sink.gates() {
			if strings.HasPrefix(g, "placeholder") || strings.HasPrefix(g, "write-blocked") || strings.HasPrefix(g, "repeat-call") {
				gates = append(gates, g)
			}
		}
		if want := []string{"placeholder:refused", "write-blocked:refused", "repeat-call:memo"}; !slices.Equal(gates, want) {
			t.Fatalf("run %d: gates %v, want %v", n, gates, want)
		}
		h, _ := r.Mem.Get(context.Background(), "th")
		repeat := map[string]bool{}
		for _, b := range h[len(h)-2].Content.Blocks {
			if b.Type == "tool_result" {
				repeat[b.ToolUseID] = strings.HasPrefix(b.Content, RepeatNotice)
			}
		}
		if repeat["t3"] || !repeat["t4"] || len(r.MCP.calls()) != 1 {
			t.Fatalf("run %d: repeat notice placement %v, server calls %d", n, repeat, len(r.MCP.calls()))
		}
	}
}

func within(t *testing.T, d time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatal("the run hung")
	}
}

func TestToolPanicSettlesItsMemoEntry(t *testing.T) {
	same := map[string]any{"q": "up"}
	r := newRig(t,
		use(toolUse("a", "prometheus_query", same), toolUse("b", "prometheus_query", same)), // twin waits on the panicking owner
		use(toolUse("c", "prometheus_query", same)),                                         // the same call next round
		say(finalText))
	var n atomic.Int32
	r.MCP.Do = func(context.Context, string, map[string]any) (string, error) {
		if n.Add(1) == 1 {
			panic("nil map")
		}
		return `{"v":1}`, nil
	}
	within(t, 5*time.Second, func() {
		got, err := r.Inv.Investigate(context.Background(), "th", "q", InvestigateOptions{Mode: ModeAlert})
		if err != nil || got != finalText {
			t.Errorf("got %q err %v", got, err)
		}
	})
	r.assertAllPaired(t, "th")
	if n.Load() < 2 {
		t.Error("a panic must not be memoised: the later identical call has to run")
	}
}

func TestCancelledWaiterGetsAnErrorResultNotADoomedCall(t *testing.T) {
	same := map[string]any{"q": "up"}
	r := newRig(t, use(toolUse("a", "prometheus_query", same), toolUse("b", "prometheus_query", same)), say(finalText))
	ctx, cancel := context.WithCancel(context.Background())
	r.MCP.Do = func(ctx context.Context, _ string, _ map[string]any) (string, error) {
		go func() { time.Sleep(30 * time.Millisecond); cancel() }()
		<-ctx.Done()
		return "", ctx.Err()
	}
	r.LLM.Err = func(ctx context.Context) error { return ctx.Err() }
	within(t, 5*time.Second, func() {
		_, _ = r.Inv.Investigate(ctx, "th", "q", InvestigateOptions{Mode: ModeAlert})
	})
	if n := len(r.MCP.calls()); n != 1 {
		t.Errorf("the waiter started its own call: %d server calls", n)
	}
	h, _ := r.Mem.Get(context.Background(), "th")
	assertPaired(t, "stored", h)
}

// A Valkey-backed memory refuses a cancelled ctx; the message that completes a tool pair must not use it.
func TestCancelledRunLeavesNoUnansweredToolUseInValkey(t *testing.T) {
	mr := miniredis.RunT(t)
	port, _ := strconv.Atoi(mr.Port())
	c, err := cache.New(context.Background(), cache.Config{Host: mr.Host(), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	r := newRig(t, use(toolUse("a", "k8s_list_pods", nil), toolUse("b", "prometheus_query", nil)), say(finalText))
	r.Mem = memory.New(&ctxCache{c})
	d := r.Inv.d
	d.Memory = r.Mem
	inv, _ := New(d)
	ctx, cancel := context.WithCancel(context.Background())
	r.MCP.Do = func(ctx context.Context, _ string, _ map[string]any) (string, error) { cancel(); return "", ctx.Err() }
	r.LLM.Err = func(ctx context.Context) error { return ctx.Err() }
	_, err = inv.Investigate(ctx, "th", "q", InvestigateOptions{Mode: ModeConversation, MaxToolRounds: intp(5)})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	h, err := r.Mem.Get(context.Background(), "th")
	if err != nil {
		t.Fatal(err)
	}
	assertPaired(t, "valkey history", h)
	if last := h[len(h)-1]; last.Role != "user" || len(last.Content.Blocks) < 2 {
		t.Errorf("the tool results were not stored: %+v", last)
	}
}

// ctxCache makes the cache honour a cancelled ctx the way valkey-go does (miniredis alone would not
// notice it on the in-process path).
type ctxCache struct{ cache.Client }

func (c *ctxCache) Set(ctx context.Context, k, v string, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.Client.Set(ctx, k, v, ttl)
}

func (c *ctxCache) Get(ctx context.Context, k string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	return c.Client.Get(ctx, k)
}

func TestThreadClusterFallback(t *testing.T) {
	r := newRig(t, use(toolUse("a", "k8s_list_pods", nil)), say(finalText))
	d := r.Inv.d
	d.Clusters = cluster.Registry{Strict: true, Names: []string{"dev", "stg"}, Local: "dev"}
	d.ThreadClusterFallback = func(_ context.Context, th string) (string, bool) { return "stg", th == "th" }
	inv, _ := New(d)
	if _, err := inv.Investigate(context.Background(), "th", "pods?", conv()); err != nil {
		t.Fatal(err)
	}
	if m := firstUser(t, r, "th"); !strings.Contains(m, "[Cluster: stg]") {
		t.Errorf("message %q", m)
	}
}

// A panic while handling a result (the injection guard reads untrusted tool output) must answer that
// call with an error and let the run go on, never unwind Investigate with the tool_use stored.
func TestGuardPanicAnswersThatCallAndTheRunContinues(t *testing.T) {
	r := newRig(t, use(toolUse("a", "k8s_list_pods", map[string]any{"namespace": "a"}), toolUse("b", "prometheus_query", map[string]any{"q": "up"})), say(finalText))
	r.MCP.Do = func(_ context.Context, name string, _ map[string]any) (string, error) {
		return "result of " + name, nil
	}
	r.Inv.testGuard = func(raw string) {
		if strings.Contains(raw, "k8s_list_pods") {
			panic("regexp blew up")
		}
	}
	got, err := r.Inv.Investigate(context.Background(), "th", "q", InvestigateOptions{Mode: ModeAlert})
	if err != nil || got != finalText {
		t.Fatalf("got %q err %v", got, err)
	}
	h, _ := r.Mem.Get(context.Background(), "th")
	res := map[string]string{}
	for _, b := range h[len(h)-2].Content.Blocks {
		res[b.ToolUseID] = b.Content
	}
	if !strings.HasPrefix(res["a"], "Error: the tool call failed unexpectedly") || res["b"] != "result of prometheus_query" {
		t.Errorf("results %v", res)
	}
	r.assertAllPaired(t, "th")
}
