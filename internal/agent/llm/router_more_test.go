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

func TestLateralHopWithinLightDoesNotEscalate(t *testing.T) {
	c := &calls{}
	light1 := &fake{name: "light1", log: c, fn: func(n int, _ []wire.Message) (wire.Response, error) {
		if n == 1 {
			return wire.Response{}, errors.New("transient failure")
		}
		return answer("L1"), nil
	}}
	bs := map[string]backend.Backend{"light1": light1, "light2": says(c, "light2", answer("L2")), "heavy1": says(c, "heavy1", answer("H"))}
	r := router(t, bs, []string{"heavy1"}, []string{"light1", "light2"}, nil, NewHealth(0, 0, time.Now), "")
	ctx := lightCtx()
	if res := chat(t, r, ctx); text(res) != "L2" {
		t.Fatal(text(res))
	}
	wantCalls(t, c, "light1", "light2")
	if res := chat(t, r, ctx); text(res) != "L1" {
		t.Fatal(text(res))
	}
	wantCalls(t, c, "light1", "light2", "light1")
}

func TestCoolingBackendIsSkipped(t *testing.T) {
	c := &calls{}
	bs := map[string]backend.Backend{"light1": throws(c, "light1", "backend down"), "heavy1": says(c, "heavy1", answer("H"))}
	r := router(t, bs, []string{"heavy1"}, []string{"light1"}, nil, NewHealth(1, time.Minute, time.Now), "")
	chat(t, r, lightCtx())
	wantCalls(t, c, "light1", "heavy1")
	c.reset()
	chat(t, r, lightCtx())
	wantCalls(t, c, "heavy1") // light1 not even attempted: the 240 s saved
}

func TestSkippingALightBackendIsNotEscalating(t *testing.T) {
	c := &calls{}
	bs := map[string]backend.Backend{"light1": throws(c, "light1", "backend down"), "light2": says(c, "light2", answer("L2")), "heavy1": says(c, "heavy1", answer("H"))}
	r := router(t, bs, []string{"heavy1"}, []string{"light1", "light2"}, nil, NewHealth(1, time.Minute, time.Now), "")
	ctx := lightCtx()
	chat(t, r, ctx)
	c.reset()
	if res := chat(t, r, ctx); text(res) != "L2" {
		t.Fatal(text(res))
	}
	wantCalls(t, c, "light2")
	if RouteOf(ctx).Escalated() {
		t.Fatal("a skipped backend escalated the route")
	}
}

const textCalls = `{"tool_calls":[{"name":"k8s_list_pods","arguments":{}}]}`

func TestMalformedAnswerFromLastBackendIsAskedOnce(t *testing.T) {
	c := &calls{}
	r := router(t, map[string]backend.Backend{"only": seq(c, "only", answer(textCalls), answer("the RCA"))}, []string{"only"}, nil, nil, NewHealth(0, 0, time.Now), "")
	res := chat(t, r, context.Background())
	wantCalls(t, c, "only", "only")
	if text(res) != "the RCA" || res.Backend != "only" {
		t.Fatalf("%+v", res)
	}
}

func TestSecondAskIsTheLastAndThrownIsNeverRetried(t *testing.T) {
	c := &calls{}
	bad := router(t, map[string]backend.Backend{"only": says(c, "only", answer(textCalls))}, []string{"only"}, nil, nil, NewHealth(0, 0, time.Now), "")
	if _, err := bad.Chat(context.Background(), nil, nil, "sys"); err == nil || !strings.Contains(err.Error(), "tool calls written out as text") {
		t.Fatal(err)
	}
	wantCalls(t, c, "only", "only")

	c2 := &calls{}
	down := router(t, map[string]backend.Backend{"only": throws(c2, "only", "backend down")}, []string{"only"}, nil, nil, NewHealth(0, 0, time.Now), "")
	if _, err := down.Chat(context.Background(), nil, nil, "sys"); err == nil || !strings.Contains(err.Error(), "backend down") {
		t.Fatal(err)
	}
	wantCalls(t, c2, "only")
}

func TestMalformedFailsOverWhenAnotherIsLeft(t *testing.T) {
	c := &calls{}
	res := chat(t, build(t, says(c, "light1", answer("L")), says(c, "heavy1", answer(textCalls)), seq(c, "heavy2", answer(textCalls), answer("H2"))), context.Background())
	wantCalls(t, c, "heavy1", "heavy2", "heavy2") // heavy1 is not the last, heavy2 is
	if text(res) != "H2" {
		t.Fatal(text(res))
	}
}

func TestEvidenceStampOnlyIsAFailure(t *testing.T) {
	c := &calls{}
	stamp := "[EVIDENCE READ AT] 2026-11-14T10:59:03.508Z (unix 1794653943)"
	r := router(t, map[string]backend.Backend{"only": seq(c, "only", answer(stamp), answer("Cordoning worker3-vm is safe.\n[OFFER] cordon `Node/worker3-vm`"))}, []string{"only"}, nil, nil, NewHealth(0, 0, time.Now), "")
	res := chat(t, r, context.Background())
	wantCalls(t, c, "only", "only")
	if !strings.Contains(text(res), "OFFER") {
		t.Fatal(text(res))
	}
	cites := &calls{}
	ok := router(t, map[string]backend.Backend{"only": says(cites, "only", answer("Nodes are healthy.\n"+stamp))}, []string{"only"}, nil, nil, NewHealth(0, 0, time.Now), "")
	chat(t, ok, context.Background())
	wantCalls(t, cites, "only")
}

// lanes: deepseek, chatgpt heavy; agus light.
func lanes(t *testing.T, c *calls, h1, h2, l1 backend.Backend, descend string) *Router {
	return router(t, map[string]backend.Backend{"deepseek": h1, "chatgpt": h2, "agus": l1},
		[]string{"deepseek", "chatgpt"}, []string{"agus"}, map[string]string{"agus": "agus-model"}, NewHealth(2, 120*time.Second, time.Now), descend)
}

const (
	noMoney   = "402 Insufficient Balance (request_id: x)"
	noCredits = "429 You have no credits remaining."
)

func TestEveryHeavyOutOfCreditDescendsAndSaysSo(t *testing.T) {
	c := &calls{}
	r := lanes(t, c, throws(c, "deepseek", noMoney), throws(c, "chatgpt", noCredits), says(c, "agus", answer("from agus")), "credit")
	res := chat(t, r, context.Background())
	wantCalls(t, c, "deepseek", "chatgpt", "agus")
	if text(res) != "from agus" || res.Backend != "agus" || res.Route != "light" || res.Model != "agus-model" || res.Descended != "heavy out of credit" {
		t.Fatalf("%+v", res)
	}
}

func TestNextCallSkipsBenchedHeavyAndStillSaysDescended(t *testing.T) {
	c := &calls{}
	r := lanes(t, c, throws(c, "deepseek", noMoney), throws(c, "chatgpt", noCredits), says(c, "agus", answer("ok")), "credit")
	chat(t, r, context.Background())
	c.reset()
	res := chat(t, r, context.Background())
	wantCalls(t, c, "agus") // no request to a backend known to be out of credit
	if res.Descended != "heavy out of credit" {
		t.Fatalf("%+v", res)
	}
}

func TestAuthAndMixedDescentWording(t *testing.T) {
	c := &calls{}
	r := lanes(t, c, throws(c, "deepseek", "401 Unauthorized"), throws(c, "chatgpt", "401 Incorrect API key provided"), says(c, "agus", answer("ok")), "credit")
	if res := chat(t, r, context.Background()); res.Descended != "heavy key refused" {
		t.Fatalf("%+v", res)
	}
	r = lanes(t, c, throws(c, "deepseek", noMoney), throws(c, "chatgpt", "401 Unauthorized"), says(c, "agus", answer("ok")), "credit")
	if res := chat(t, r, context.Background()); res.Descended != "heavy out of credit / key refused" {
		t.Fatalf("%+v", res)
	}
}

func TestHeavyFailureThatIsNotMoneyNeverDescends(t *testing.T) {
	for _, second := range []string{"Request timed out", "backend down"} {
		c := &calls{}
		r := lanes(t, c, throws(c, "deepseek", noMoney), throws(c, "chatgpt", second), says(c, "agus", answer("x")), "credit")
		if _, err := r.Chat(context.Background(), nil, nil, "sys"); err == nil || !strings.Contains(err.Error(), "all LLM backends failed") {
			t.Fatal(err)
		}
		if slices.Contains(c.get(), "agus") {
			t.Fatalf("%s: light lane entered", second)
		}
	}
	c := &calls{}
	r := lanes(t, c, throws(c, "deepseek", noMoney), says(c, "chatgpt", wire.Response{StopReason: "end_turn"}), says(c, "agus", answer("x")), "credit")
	if _, err := r.Chat(context.Background(), nil, nil, "sys"); err == nil {
		t.Fatal("expected failure")
	}
	if slices.Contains(c.get(), "agus") {
		t.Fatal("a malformed heavy answer descended")
	}
}

func TestDescendNeverKeepsUpOnly(t *testing.T) {
	c := &calls{}
	r := lanes(t, c, throws(c, "deepseek", noMoney), throws(c, "chatgpt", noCredits), says(c, "agus", answer("x")), "never")
	if _, err := r.Chat(context.Background(), nil, nil, "sys"); err == nil {
		t.Fatal("expected failure")
	}
	wantCalls(t, c, "deepseek", "chatgpt")
}

func TestBackendInBothLanesTriedOnce(t *testing.T) {
	c := &calls{}
	bs := map[string]backend.Backend{"a": throws(c, "a", "backend down"), "b": throws(c, "b", "backend down"), "c": says(c, "c", answer("c"))}
	r := router(t, bs, []string{"b", "c"}, []string{"a", "b"}, nil, NewHealth(0, 0, time.Now), "")
	chat(t, r, lightCtx())
	wantCalls(t, c, "a", "b", "c")
}

// A cooling backend is reported with its LAST failure, so a person reads why.
func TestSkippedBackendReportsItsLastFailure(t *testing.T) {
	c := &calls{}
	r := lanes(t, c, throws(c, "deepseek", noMoney), throws(c, "chatgpt", "backend down"), says(c, "agus", answer("x")), "credit")
	_, _ = r.Chat(context.Background(), nil, nil, "sys")
	_, err := r.Chat(context.Background(), nil, nil, "sys")
	var all *AllBackendsFailedError
	if !errors.As(err, &all) || !strings.Contains(all.Failures[0].Summary, "(not retried yet)") || all.Failures[0].Kind != KindCredit {
		t.Fatalf("%v", err)
	}
}

func TestCancelledCallerStopsTheChainAndSparesHealth(t *testing.T) {
	c := &calls{}
	ctx, cancel := context.WithCancel(context.Background())
	first := &fake{name: "light1", log: c, fn: func(int, []wire.Message) (wire.Response, error) {
		cancel()
		return wire.Response{}, context.Canceled
	}}
	h := NewHealth(1, time.Minute, time.Now)
	r := router(t, map[string]backend.Backend{"light1": first, "heavy1": says(c, "heavy1", answer("H"))}, []string{"heavy1"}, []string{"light1"}, nil, h, "")
	if _, err := r.Chat(WithRoute(ctx, RouteLight), nil, nil, "sys"); err == nil {
		t.Fatal("expected failure")
	}
	wantCalls(t, c, "light1")
	if h.Cooling("light1") {
		t.Fatal("a caller's cancel benched the backend")
	}
}

// TestRouterConcurrentRuns: many investigations share one router, one health and one failure
// map; each must see only its own escalation (run under -race in CI).
func TestRouterConcurrentRuns(t *testing.T) {
	sink := &calls{}
	flaky := &fake{name: "x", log: sink, fn: func(_ int, m []wire.Message) (wire.Response, error) {
		if strings.HasPrefix(m[0].Content.Text, "bad") {
			return wire.Response{}, errors.New("light down")
		}
		return answer("L"), nil
	}}
	heavy := says(sink, "x", answer("H"))
	h := NewHealth(1000, time.Minute, time.Now) // shared and exercised, never benching
	r := router(t, map[string]backend.Backend{"light1": flaky, "heavy1": heavy}, []string{"heavy1"}, []string{"light1"}, nil, h, "")
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bad := i%2 == 0
			who := "good"
			if bad {
				who = "bad"
			}
			ctx := lightCtx()
			for range 5 {
				res, err := r.Chat(ctx, []wire.Message{{Role: "user", Content: wire.Content{Text: who}}}, nil, "sys")
				if err != nil {
					t.Error(err)
					return
				}
				if want := map[bool]string{true: "heavy1", false: "light1"}[bad]; res.Backend != want {
					t.Errorf("%s run answered by %s", who, res.Backend)
				}
			}
			if RouteOf(ctx).Escalated() != bad {
				t.Errorf("%s run escalated=%v", who, RouteOf(ctx).Escalated())
			}
		}()
	}
	wg.Wait()

	// Phase 2: threshold 1 and failing backends, so benching, skipped() and the failure map run under -race.
	h2 := NewHealth(1, time.Minute, time.Now)
	dead := throws(sink, "x", "backend down")
	r2 := router(t, map[string]backend.Backend{"light1": dead, "heavy1": says(sink, "x", answer("H")), "heavy2": dead}, []string{"heavy1", "heavy2"}, []string{"light1"}, nil, h2, "")
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				_, _ = r2.Chat(lightCtx(), nil, nil, "sys")
				_, _ = r2.Chat(context.Background(), nil, nil, "sys")
			}
		}()
	}
	wg.Wait()
}

func TestCancelledCallDoesNotOverwriteCreditRecord(t *testing.T) {
	c := &calls{}
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	deep := &fake{name: "deepseek", log: c, fn: func(int, []wire.Message) (wire.Response, error) {
		n++
		if n != 2 {
			return wire.Response{}, errors.New(noMoney)
		}
		cancel()
		return wire.Response{}, context.Canceled
	}}
	h := NewHealth(2, time.Minute, time.Now)
	r := lanes(t, c, deep, throws(c, "chatgpt", noCredits), says(c, "agus", answer("ok")), "credit")
	r.health = h
	chat(t, r, context.Background()) // both heavy out of credit: descends, both benched, records are credit
	h.Succeeded("deepseek")          // re-open it, so the next call asks it and the caller cancels mid-flight
	_, _ = r.Chat(ctx, nil, nil, "sys")
	r.mu.Lock()
	got := r.lastFailure["deepseek"].Kind
	r.mu.Unlock()
	if got != KindCredit {
		t.Fatalf("last failure kind %s, want credit", got)
	}
	res := chat(t, r, context.Background())
	if res.Descended != "heavy out of credit" {
		t.Fatalf("descent blocked: %+v", res)
	}
}

func TestUnknownRouteFailsSafeToHeavy(t *testing.T) {
	for _, route := range []string{"", "Heavy", "LIGHT", "x"} {
		c := &calls{}
		chat(t, build(t, says(c, "light1", answer("L")), says(c, "heavy1", answer("H")), nil), WithRoute(context.Background(), route))
		wantCalls(t, c, "heavy1")
	}
}
