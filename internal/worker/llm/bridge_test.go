package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsllm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// testdata/bridge_expected.json is the TypeScript callLLM (worker src/llm.ts) run on these
// requests by a throwaway tsx script against a local mock backend, with the reply JSON.stringify'd
// as worker.ts sends it; never edited by hand.
type bridgeCase struct {
	Name      string                `json:"name"`
	Env       map[string]string     `json:"env"`
	Suffix    string                `json:"suffix"`
	RequestID string                `json:"requestId"`
	Messages  []wire.Message        `json:"messages"`
	Tools     []wire.ToolDefinition `json:"tools"`
	System    string                `json:"system"`
	TraceID   string                `json:"traceId"`
	Replies   []struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body"`
	} `json:"replies"`
	Seen []struct {
		Body map[string]any `json:"body"`
	} `json:"seen"`
	Reply string `json:"reply"`
}

func loadCases(t *testing.T) []bridgeCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/bridge_expected.json")
	if err != nil {
		t.Fatal(err)
	}
	var cs []bridgeCase
	if err := json.Unmarshal(raw, &cs); err != nil {
		t.Fatal(err)
	}
	return cs
}

// mock serves the case's replies in order (the last repeats) and records each request body.
func mock(t *testing.T, c bridgeCase) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var seen []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		rep := c.Replies[min(len(seen), len(c.Replies)-1)]
		seen = append(seen, body)
		mu.Unlock()
		w.Header().Set("Retry-After-Ms", "1") // the SDK-like retry must not slow the test
		w.WriteHeader(rep.Status)
		var compact bytes.Buffer // the TS mock sent compact JSON; the fixture is indented
		_ = json.Compact(&compact, rep.Body)
		_, _ = w.Write(compact.Bytes())
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func bridgeFor(t *testing.T, c bridgeCase, baseURL string) *Bridge {
	t.Helper()
	cfg, err := ConfigFromEnv(func(k string) string {
		if k == "LLM_BASE_URL" {
			return baseURL + c.Suffix
		}
		return c.Env[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewBridge(cfg, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func run(t *testing.T, c bridgeCase) (reply string, seen []map[string]any) {
	srv, got := mock(t, c)
	rep := bridgeFor(t, c, srv.URL).Handle(context.Background(), sqsllm.Request{RequestID: c.RequestID, Messages: c.Messages, Tools: c.Tools, SystemPrompt: c.System, TraceID: c.TraceID})
	b, err := rep.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return string(b), *got
}

func budget(body map[string]any) any {
	if v, ok := body["max_tokens"]; ok {
		return v
	}
	return body["max_completion_tokens"]
}

func TestHandleEachFormat(t *testing.T) {
	for _, c := range loadCases(t) {
		if c.Name == "openai_500" { // error text differs by ruling, see TestLLMErrorIsReplyNotPanic
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			got, seen := run(t, c)
			if got != c.Reply {
				t.Errorf("reply\n got %s\nwant %s", got, c.Reply)
			}
			if len(seen) != len(c.Seen) {
				t.Fatalf("requests: got %d, TS sent %d", len(seen), len(c.Seen))
			}
			for i := range seen {
				if !reflect.DeepEqual(seen[i], c.Seen[i].Body) {
					t.Errorf("request %d body\n got %v\nwant %v", i, seen[i], c.Seen[i].Body)
				}
			}
		})
	}
}

func TestEmptyTokenExhaustionLikeTS(t *testing.T) {
	want := map[string]int{"openai_empty_then_ok": 2, "openai_empty_twice": 2, "anthropic_empty_then_ok": 2, "openai_partial_not_retried": 1}
	n := 0
	for _, c := range loadCases(t) {
		if w, ok := want[c.Name]; ok {
			n++
			if _, seen := run(t, c); len(seen) != w || (w == 2 && budget(seen[1]) != 2*budget(seen[0]).(float64)) {
				t.Errorf("%s: %d requests %v", c.Name, len(seen), seen)
			}
		}
	}
	if n != len(want) {
		t.Fatalf("fixture lacks cases: %d of %d", n, len(want))
	}
}

func TestLLMErrorIsReplyNotPanic(t *testing.T) {
	for _, c := range loadCases(t) {
		if !strings.HasSuffix(c.Name, "_500") {
			continue
		}
		got, _ := run(t, c)
		var r sqsllm.Response
		if err := json.Unmarshal([]byte(got), &r); err != nil || r.RequestID != "req-1" || r.Response != nil || !strings.Contains(r.Error, "500") || strings.Contains(got, c.Env["LLM_API_KEY"]) {
			t.Errorf("%s: %s %v", c.Name, got, err)
		}
		if c.Name == "anthropic_500" && r.Error != "Anthropic API 500: {\"error\":{\"message\":\"boom\"}}" {
			t.Errorf("anthropic text: %q", r.Error)
		}
	}
	// a dead backend: no URL (the private host) and no key in the reply
	c := loadCases(t)[0]
	srv, _ := mock(t, c)
	b := bridgeFor(t, c, srv.URL)
	srv.Close()
	rep := b.Handle(context.Background(), sqsllm.Request{RequestID: "r"})
	if rep.Error == "" || strings.Contains(rep.Error, srv.URL) || strings.Contains(rep.Error, c.Env["LLM_API_KEY"]) {
		t.Errorf("connection error: %q", rep.Error)
	}
}

func TestUnknownFormatFailsAtStart(t *testing.T) {
	if _, err := NewBridge(Config{APIFormat: "bedrock"}, nil); err == nil || !strings.Contains(err.Error(), `"bedrock"`) {
		t.Errorf("got %v", err)
	}
}

func TestRequiredEnvFailsAtStart(t *testing.T) {
	for _, f := range []string{"openai", "anthropic", "agent-builder"} {
		if _, err := NewBridge(Config{APIFormat: f, Options: wire.Options{Model: "m"}}, nil); err == nil || !strings.Contains(err.Error(), "LLM_BASE_URL") {
			t.Errorf("%s without base url: %v", f, err)
		}
	}
	for _, f := range []string{"openai", "anthropic"} {
		if _, err := NewBridge(Config{APIFormat: f, BaseURL: "http://x"}, nil); err == nil || !strings.Contains(err.Error(), "LLM_MODEL") {
			t.Errorf("%s without model: %v", f, err)
		}
	}
	if _, err := NewBridge(Config{APIFormat: "agent-builder", BaseURL: "http://x"}, nil); err != nil {
		t.Errorf("agent-builder needs no model: %v", err)
	}
}

type panicRT struct{}

func (panicRT) RoundTrip(*http.Request) (*http.Response, error) { panic("boom") }

func TestHandleRecoversPanic(t *testing.T) {
	b, err := NewBridge(Config{APIFormat: "openai", BaseURL: "http://x", Options: wire.Options{Model: "m"}}, &http.Client{Transport: panicRT{}})
	if err != nil {
		t.Fatal(err)
	}
	rep := b.Handle(context.Background(), sqsllm.Request{RequestID: "r1"})
	if rep.RequestID != "r1" || rep.Response != nil || !strings.Contains(rep.Error, "panic") {
		t.Errorf("%+v", rep)
	}
}

func TestReplyEncodeKeepsHTMLChars(t *testing.T) {
	b, err := sqsllm.Response{RequestID: "r", Error: "a<b>&c"}.Encode()
	if err != nil || string(b) != `{"requestId":"r","error":"a<b>&c"}` {
		t.Errorf("%s %v", b, err)
	}
}

func TestConfigFromEnvDefaults(t *testing.T) {
	c, err := ConfigFromEnv(func(k string) string { return map[string]string{"LLM_SEED": "0", "LLM_TEMPERATURE": "0"}[k] })
	if err != nil || c.APIFormat != "openai" || c.APIKey != "none" || c.Options.MaxTokens != 8096 || c.Options.Seed == nil || c.Options.Temperature == nil {
		t.Errorf("%+v %v", c, err)
	}
	if _, err := ConfigFromEnv(func(k string) string { return map[string]string{"LLM_MAX_TOKENS": "x"}[k] }); err == nil {
		t.Error("bad LLM_MAX_TOKENS accepted")
	}
}
