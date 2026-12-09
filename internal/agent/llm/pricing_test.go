package llm

import "testing"

func TestBackendPricesMatchTS(t *testing.T) {
	g := loadGolden(t)
	env := map[string]string{
		"LLM_BACKEND_1_NAME": "chatgpt", "LLM_BACKEND_1_PRICE_INPUT": "0.05", "LLM_BACKEND_1_PRICE_OUTPUT": "0.40",
		"LLM_BACKEND_2_NAME": "private-llm-agus",
		"LLM_BACKEND_3_NAME": "haiku", "LLM_BACKEND_3_KIND": "claude", "LLM_BACKEND_3_PRICE_INPUT": "1", "LLM_BACKEND_3_PRICE_OUTPUT": "5", "LLM_BACKEND_3_PRICE_CACHE_READ": "0.1",
		"LLM_BACKEND_4_NAME": "bad", "LLM_BACKEND_4_PRICE_INPUT": "abc", "LLM_BACKEND_4_PRICE_OUTPUT": "1",
		"LLM_BACKEND_5_NAME": "half", "LLM_BACKEND_5_PRICE_INPUT": "1",
		"LLM_BACKEND_6_NAME": "oa", "LLM_BACKEND_6_KIND": "openai-compatible", "LLM_BACKEND_6_PRICE_INPUT": "0.05", "LLM_BACKEND_6_PRICE_OUTPUT": "0.4", "LLM_BACKEND_6_PRICE_CACHE_READ": "0.005",
		"LLM_BACKEND_7_NAME": "badcache", "LLM_BACKEND_7_PRICE_INPUT": "1", "LLM_BACKEND_7_PRICE_OUTPUT": "2", "LLM_BACKEND_7_PRICE_CACHE_READ": "-1",
		"LLM_BACKEND_8_NAME": "ck", "LLM_BACKEND_8_KIND": " claude ", "LLM_BACKEND_8_PRICE_INPUT": " 3 ", "LLM_BACKEND_8_PRICE_OUTPUT": "0x10", "LLM_BACKEND_8_PRICE_CACHE_READ": "1e-1",
	}
	got := BackendPrices(lookup(env))
	if len(got) != len(g.Prices) {
		t.Fatalf("%d prices, want %d: %v", len(got), len(g.Prices), got)
	}
	for name, w := range g.Prices {
		p, ok := got[name]
		if !ok || p.Input != w.Input || p.Output != w.Output || p.InputIncludesCache != w.Includes || (p.CacheRead == nil) != (w.CacheRead == nil) || (w.CacheRead != nil && *p.CacheRead != *w.CacheRead) {
			t.Errorf("%s = %+v, want %+v", name, p, w)
		}
	}
}

func TestCostNoPriceIsFalse(t *testing.T) {
	if _, ok := CostUSD(nil, 1, 1, 0); ok {
		t.Fatal("a nil price must report no cost")
	}
}

// TestCostMatchesJSOnArm64Shapes compares 400 TS-computed costs bit for bit; on arm64 an unwrapped
// a*b+c fuses into an FMA and drifts in the last digit.
func TestCostMatchesJSOnArm64Shapes(t *testing.T) {
	for i, c := range loadGolden(t).Costs {
		p := Price{Input: c.Price.Input, Output: c.Price.Output, CacheRead: c.Price.CacheRead, InputIncludesCache: c.Price.Includes}
		got, ok := CostUSD(&p, c.Tokens.Input, c.Tokens.Output, c.Tokens.CacheRead)
		if !ok || got != *c.Cost {
			t.Errorf("case %d %+v: got %v want %v", i, c, got, *c.Cost)
		}
	}
}
