package llm

import (
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"math"
	"strconv"
)

// Price is what an operator states per backend, USD per million tokens. There is no built-in
// table: a contract price is not the list price, and a wrong number would look exact.
type Price struct {
	Input, Output float64
	CacheRead     *float64
	// InputIncludesCache: OpenAI's prompt_tokens contains the cached tokens, Anthropic's
	// input_tokens does not. True unless the backend's kind is claude.
	InputIncludesCache bool
}

func usd(raw string) (float64, bool) {
	if jsstr.Trim(raw) == "" {
		return 0, false
	}
	n, ok := jsNumber(raw)
	if !ok || math.IsInf(n, 0) || n < 0 {
		return 0, false
	}
	return n, true
}

// BackendPrices reads LLM_BACKEND_<N>_PRICE_*. A backend without both input and output (valid)
// has no entry: tokens only, never a $0 that reads as free.
func BackendPrices(getenv func(string) string) map[string]Price {
	out := map[string]Price{}
	for i := 1; i <= maxBackends; i++ {
		key := func(f string) string { return "LLM_BACKEND_" + strconv.Itoa(i) + "_" + f }
		name := jsstr.Trim(getenv(key("NAME")))
		if name == "" {
			continue
		}
		in, ok1 := usd(getenv(key("PRICE_INPUT")))
		o, ok2 := usd(getenv(key("PRICE_OUTPUT")))
		if !ok1 || !ok2 {
			continue
		}
		p := Price{Input: in, Output: o, InputIncludesCache: jsstr.Trim(getenv(key("KIND"))) != "claude"}
		if c, ok := usd(getenv(key("PRICE_CACHE_READ"))); ok {
			p.CacheRead = &c
		}
		out[name] = p
	}
	return out
}

// CostUSD is the cost of these tokens, false when there is no price. Cache reads count only when
// priced. Every product is wrapped in float64() so arm64 does not fuse a*b+c into an FMA and drift
// from JS in the last digit.
func CostUSD(p *Price, input, output, cacheRead int) (float64, bool) {
	if p == nil {
		return 0, false
	}
	in, out, cr := float64(input), float64(output), float64(cacheRead)
	if p.CacheRead == nil {
		return (float64(in*p.Input) + float64(out*p.Output)) / 1_000_000, true
	}
	full := in
	if p.InputIncludesCache {
		full = math.Max(0, in-cr)
	}
	return (float64(full*p.Input) + float64(out*p.Output) + float64(cr**p.CacheRead)) / 1_000_000, true
}
