package backend

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

var ctx = context.Background()

func userMsg(s string) []wire.Message {
	return []wire.Message{{Role: "user", Content: wire.Content{Text: s}}}
}

// recorder answers each request with next(n) and keeps the bodies.
type recorder struct {
	mu     sync.Mutex
	bodies []map[string]any
	paths  []string
	heads  []http.Header
}

func (r *recorder) server(t *testing.T, next func(n int, b map[string]any) (int, string)) *httptest.Server {
	t.Helper()
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		r.mu.Lock()
		r.bodies = append(r.bodies, m)
		r.paths = append(r.paths, req.URL.Path)
		r.heads = append(r.heads, req.Header.Clone())
		n++
		i := n
		r.mu.Unlock()
		code, body := next(i, m)
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const okChat = `{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}]}`
const rejectMax = `{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead."}}`

func tokenParam(b map[string]any) string {
	if _, ok := b["max_tokens"]; ok {
		return "max_tokens"
	}
	return "max_completion_tokens"
}

func TestAccessors(t *testing.T) {
	c := NewClaude(ClaudeOptions{APIKey: "k", Model: "claude-opus-5", MaxTokens: 32000})
	o := NewOpenAI(OpenAIOptions{BaseURL: "http://x/v1", Model: "qwen", MaxTokens: 24000})
	if c.Model() != "claude-opus-5" || c.MaxTokens() != 32000 || o.Model() != "qwen" || o.MaxTokens() != 24000 {
		t.Fatal("accessors")
	}
	var _ Backend = c
	var _ Backend = o
}

func TestClaudeWire(t *testing.T) {
	var r recorder
	srv := r.server(t, func(int, map[string]any) (int, string) {
		return 200, `{"content":[],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	})
	_, err := NewClaude(ClaudeOptions{APIKey: "k", Model: "m", MaxTokens: 5, Effort: "low", BaseURL: srv.URL, HTTP: srv.Client()}).Chat(ctx, userMsg("hi"), nil, "sys")
	if err != nil {
		t.Fatal(err)
	}
	if r.paths[0] != "/v1/messages" || r.bodies[0]["max_tokens"] != float64(5) {
		t.Fatalf("%v %v", r.paths, r.bodies[0])
	}
	if oc, _ := json.Marshal(r.bodies[0]["output_config"]); string(oc) != `{"effort":"low"}` {
		t.Fatalf("output_config %s", oc)
	}
	if sys, _ := json.Marshal(r.bodies[0]["system"]); !strings.Contains(string(sys), "cache_control") {
		t.Fatalf("prompt cache off: %s", sys)
	}
	if r.heads[0].Get("x-api-key") != "k" {
		t.Fatal("key")
	}
}

func TestClaudeNoEffortNoOutputConfig(t *testing.T) {
	var r recorder
	srv := r.server(t, func(int, map[string]any) (int, string) { return 200, `{"content":[],"stop_reason":"end_turn"}` })
	if _, err := NewClaude(ClaudeOptions{APIKey: "k", Model: "m", BaseURL: srv.URL}).Chat(ctx, userMsg("hi"), nil, "s"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.bodies[0]["output_config"]; ok {
		t.Fatal("output_config sent")
	}
}

func TestClaudeDefaultBaseURL(t *testing.T) {
	if NewClaude(ClaudeOptions{}).baseURL != "https://api.anthropic.com" {
		t.Fatal("default base url")
	}
}

// Claude 400s at round 2 unless thinking blocks come back byte-identical, in order.
func TestClaudeReplaysThinkingWhole(t *testing.T) {
	first := `{"content":[{"type":"thinking","thinking":"hmm é","signature":"SIG=="},{"type":"redacted_thinking","data":"ENC"},{"type":"tool_use","id":"t1","name":"f","input":{"a":[1,{"b":"c"}]}}],"stop_reason":"tool_use"}`
	var r recorder
	srv := r.server(t, func(n int, _ map[string]any) (int, string) {
		if n == 1 {
			return 200, first
		}
		return 200, `{"content":[],"stop_reason":"end_turn"}`
	})
	c := NewClaude(ClaudeOptions{APIKey: "k", Model: "m", BaseURL: srv.URL})
	got, err := c.Chat(ctx, userMsg("go"), nil, "s")
	if err != nil {
		t.Fatal(err)
	}
	hist := append(userMsg("go"), wire.Message{Role: "assistant", Content: wire.Content{Blocks: got.Content}})
	if _, err := c.Chat(ctx, hist, nil, "s"); err != nil {
		t.Fatal(err)
	}
	var want, sent []any
	var orig struct{ Content []any }
	_ = json.Unmarshal([]byte(first), &orig)
	want = orig.Content
	sent = r.bodies[1]["messages"].([]any)[1].(map[string]any)["content"].([]any)
	wb, _ := json.Marshal(want)
	sb, _ := json.Marshal(sent)
	if string(wb) != string(sb) {
		t.Fatalf("replay differs\nsent %s\nwant %s", sb, wb)
	}
}

func openAI(srv *httptest.Server) *OpenAI {
	return NewOpenAI(OpenAIOptions{BaseURL: srv.URL, APIKey: "k", Model: "m", MaxTokens: 100, HTTP: srv.Client()})
}

func TestOpenAISwitchesOnceAndRemembers(t *testing.T) {
	var r recorder
	srv := r.server(t, func(_ int, m map[string]any) (int, string) {
		if _, ok := m["max_tokens"]; ok {
			return 400, rejectMax
		}
		return 200, okChat
	})
	o := openAI(srv)
	for i := 0; i < 2; i++ {
		if _, err := o.Chat(ctx, userMsg("hi"), nil, "s"); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, b := range r.bodies {
		got = append(got, tokenParam(b))
	}
	if strings.Join(got, ",") != "max_tokens,max_completion_tokens,max_completion_tokens" {
		t.Fatal(got)
	}
}

func TestOpenAINeverSwitchesOnAcceptance(t *testing.T) {
	var r recorder
	srv := r.server(t, func(int, map[string]any) (int, string) { return 200, okChat })
	o := openAI(srv)
	for i := 0; i < 3; i++ {
		_, _ = o.Chat(ctx, userMsg("hi"), nil, "s")
	}
	for _, b := range r.bodies {
		if tokenParam(b) != "max_tokens" {
			t.Fatal("switched")
		}
	}
}

func TestOpenAIUnrelatedFailurePropagates(t *testing.T) {
	cases := []struct {
		code int
		body string
	}{
		{400, `context_length_exceeded`},
		{429, `max_completion_tokens`},
	}
	for _, c := range cases {
		var r recorder
		srv := r.server(t, func(int, map[string]any) (int, string) { return c.code, c.body })
		o := NewOpenAI(OpenAIOptions{BaseURL: srv.URL, Model: "m", MaxTokens: 1, HTTP: srv.Client()})
		_, err := o.Chat(ctx, userMsg("hi"), nil, "s")
		if err == nil || !strings.Contains(err.Error(), "OpenAI API") {
			t.Fatalf("%d: %v", c.code, err)
		}
		if c.code == 400 && len(r.bodies) != 1 {
			t.Fatalf("retried: %d", len(r.bodies))
		}
		if c.code == 400 && tokenParam(r.bodies[0]) != "max_tokens" {
			t.Fatal("param")
		}
	}
}

// A second 400 after switching is returned, not retried again.
func TestOpenAIRetriesOnce(t *testing.T) {
	var r recorder
	srv := r.server(t, func(int, map[string]any) (int, string) { return 400, rejectMax })
	if _, err := openAI(srv).Chat(ctx, userMsg("hi"), nil, "s"); err == nil {
		t.Fatal("want error")
	}
	if len(r.bodies) != 2 {
		t.Fatalf("calls %d", len(r.bodies))
	}
}

func TestOpenAIKeepsReasoning(t *testing.T) {
	var r recorder
	srv := r.server(t, func(int, map[string]any) (int, string) {
		return 200, `{"choices":[{"message":{"content":"a","reasoning_content":"why"},"finish_reason":"stop"}]}`
	})
	got, err := openAI(srv).Chat(ctx, userMsg("hi"), nil, "s")
	if err != nil || len(got.Content) == 0 || got.Content[0].Reasoning != "why" {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestOpenAISwitchIsRaceFree(t *testing.T) {
	var accepted, rejected atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		if strings.Contains(string(b), `"max_tokens"`) {
			rejected.Add(1)
			w.WriteHeader(400)
			_, _ = w.Write([]byte(rejectMax))
			return
		}
		accepted.Add(1)
		_, _ = w.Write([]byte(okChat))
	}))
	defer srv.Close()
	o := openAI(srv)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := o.Chat(ctx, userMsg("hi"), nil, "s"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	before := rejected.Load()
	if _, err := o.Chat(ctx, userMsg("hi"), nil, "s"); err != nil {
		t.Fatal(err)
	}
	if rejected.Load() != before {
		t.Fatal("later call sent max_tokens again")
	}
	if !o.completion.Load() {
		t.Fatal("not switched")
	}
}
