package llm

import (
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/llm/backend"
)

func TestRouterRegistryNilUnlessRouter(t *testing.T) {
	env := lookup(map[string]string{"LLM_BACKEND_1_NAME": "q", "LLM_BACKEND_1_KIND": "private-llm", "LLM_ROUTE_HEAVY": "q"})
	if r, err := RouterRegistry("claude", env); r != nil || err != nil {
		t.Fatalf("got %v, %v", r, err)
	}
	if r, err := RouterRegistry("router", env); err != nil || len(r.Backends) != 1 {
		t.Fatalf("got %v, %v", r, err)
	}
	if _, err := RouterRegistry("router", lookup(map[string]string{"LLM_BACKEND_2_NAME": "gap"})); err == nil {
		t.Fatal("router must surface the parse error")
	}
}

func TestBuildBackendsKindsAndFallbacks(t *testing.T) {
	specs := []Spec{
		{Name: "opus", Kind: KindClaude, Model: "claude-opus-5", APIKey: "k"},
		{Name: "or", Kind: KindOpenAI, Model: "qwen", APIKey: "k", BaseURL: "http://x", MaxTokens: 32000},
		{Name: "qwen", Kind: KindPrivate},
	}
	m := BuildBackends(specs, BuildDeps{DefaultMaxTokens: 8096, Effort: "high", SQS: config.LLMSQS{RequestQueue: "g.fifo", Timeout: time.Second}})
	if len(m) != 3 {
		t.Fatalf("got %d backends", len(m))
	}
	if _, ok := m["opus"].(*backend.Claude); !ok || m["opus"].Model() != "claude-opus-5" {
		t.Errorf("opus = %T %q", m["opus"], m["opus"].Model())
	}
	if _, ok := m["or"].(*backend.OpenAI); !ok || m["or"].MaxTokens() != 32000 || m["or"].Model() != "qwen" {
		t.Errorf("or = %T max %d", m["or"], m["or"].MaxTokens())
	}
	if m["opus"].MaxTokens() != 8096 || m["qwen"].MaxTokens() != 8096 {
		t.Errorf("unset MAX_TOKENS must fall back to the global: %d %d", m["opus"].MaxTokens(), m["qwen"].MaxTokens())
	}
	if _, ok := m["qwen"].(*backend.Private); !ok {
		t.Errorf("qwen = %T", m["qwen"])
	}
}
