package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/response"
)

// testdata/agent_wire.json is the output of the TS agent's toOpenAIMessages, OpenAICompatibleClient
// and ClaudeClient (request bodies captured through a fake fetch) run by a throwaway tsx script.
type agentWire struct {
	ToOpenAI []struct {
		Name     string          `json:"name"`
		Messages []Message       `json:"messages"`
		Expected json.RawMessage `json:"expected"`
	} `json:"toOpenAI"`
	OpenAIResponse []struct {
		Name         string          `json:"name"`
		Reply        json.RawMessage `json:"reply"`
		ExpectedJSON string          `json:"expectedJSON"`
	} `json:"openaiResponse"`
	AnthropicAgent []struct {
		Name     string           `json:"name"`
		Effort   string           `json:"effort"`
		System   string           `json:"system"`
		MaxToken int              `json:"maxTokens"`
		Messages []Message        `json:"messages"`
		Tools    []ToolDefinition `json:"tools"`
		BodyText string           `json:"bodyText"`
	} `json:"anthropicAgent"`
	ClaudeThinking []struct {
		Name         string          `json:"name"`
		Data         json.RawMessage `json:"data"`
		ExpectedJSON string          `json:"expectedJSON"`
	} `json:"claudeThinking"`
}

func loadAgentWire(t *testing.T) agentWire {
	t.Helper()
	raw, err := os.ReadFile("testdata/agent_wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var g agentWire
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestOpenAIReasoningEchoMatchesTS(t *testing.T) {
	for _, c := range loadAgentWire(t).ToOpenAI {
		t.Run(c.Name, func(t *testing.T) {
			b, _ := json.Marshal(ToOpenAIMessages("", c.Messages)[1:])
			sameJSON(t, b, c.Expected)
		})
	}
}

func TestOpenAIParsesReasoningContent(t *testing.T) {
	for _, c := range loadAgentWire(t).OpenAIResponse {
		t.Run(c.Name, func(t *testing.T) {
			srv, _, _ := capture(t, string(c.Reply))
			got, err := OpenAIChat(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m", MaxTokens: 10, KeepReasoning: true}, "s", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if b, _ := response.Marshal(got); string(b) != c.ExpectedJSON {
				t.Errorf("got  %s\nwant %s", b, c.ExpectedJSON)
			}
		})
	}
}

func TestAnthropicAgentBodyMatchesTS(t *testing.T) {
	for _, c := range loadAgentWire(t).AnthropicAgent {
		t.Run(c.Name, func(t *testing.T) {
			srv, _, body := capture(t, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
			o := Options{Model: "claude-x", MaxTokens: c.MaxToken, PromptCache: true, Effort: c.Effort}
			if _, err := AnthropicMessages(context.Background(), srv.Client(), srv.URL, "k", o, c.System, c.Messages, c.Tools); err != nil {
				t.Fatal(err)
			}
			if string(*body) != c.BodyText { // byte-exact: key order is part of the cache prefix
				t.Errorf("got  %s\nwant %s", *body, c.BodyText)
			}
		})
	}
}

func TestClaudeKeepsThinkingWhole(t *testing.T) {
	for _, c := range loadAgentWire(t).ClaudeThinking {
		t.Run(c.Name, func(t *testing.T) {
			srv, _, _ := capture(t, string(c.Data))
			got, err := AnthropicMessages(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m", KeepThinking: true}, "s", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if b, _ := response.Marshal(got); string(b) != c.ExpectedJSON {
				t.Errorf("got  %s\nwant %s", b, c.ExpectedJSON)
			}
			// the worker's default still drops them
			srv2, _, _ := capture(t, string(c.Data))
			plain, err := AnthropicMessages(context.Background(), srv2.Client(), srv2.URL, "k", Options{Model: "m"}, "s", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, b := range plain.Content {
				if b.Type == "thinking" || b.Type == "redacted_thinking" || (b.Type == "text" && b.Text == "") {
					t.Errorf("worker path kept %+v", b)
				}
			}
		})
	}
}

func TestHTTPErrorTextUnchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(402)
		_, _ = w.Write([]byte(`{"error":"no credit"}`))
	}))
	defer srv.Close()
	_, err := OpenAIChat(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", nil, nil)
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != 402 || he.Label != "OpenAI API" || he.Body != `{"error":"no credit"}` {
		t.Fatalf("err = %#v", err)
	}
	if err.Error() != `OpenAI API 402: {"error":"no credit"}` {
		t.Errorf("text %q", err.Error())
	}
}

func TestAnthropicRetriesOnOption(t *testing.T) {
	recordSleeps(t)
	srv, n, _ := flaky(t, 529, 529)
	got, err := AnthropicMessages(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m", AnthropicRetries: 2}, "s", nil, nil)
	if err != nil || len(got.Content) != 1 || n.Load() != 3 {
		t.Fatalf("err %v hits %d", err, n.Load())
	}
}

// Go cannot hold a lone surrogate in a string, so TS's sanitizeForWire has nothing to do here:
// the decoder turns \ud83d into U+FFFD and the encoder repairs invalid UTF-8.
func TestNoLoneSurrogateReachesTheWire(t *testing.T) {
	var m Message
	if err := json.Unmarshal([]byte(`{"role":"user","content":"a \ud83d b"}`), &m); err != nil {
		t.Fatal(err)
	}
	cut := string([]byte("x 🔴")[:4]) // emoji cut mid-sequence
	for name, text := range map[string]string{"escaped surrogate": m.Content.Text, "byte-cut emoji": cut} {
		srv, _, body := capture(t, `{"choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}`)
		if _, err := OpenAIChat(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", []Message{{Role: "user", Content: Content{Text: text}}}, nil); err != nil {
			t.Fatal(err)
		}
		if !json.Valid(*body) || strings.Contains(string(*body), `\ud83d`) || !strings.Contains(string(*body), "�") {
			t.Errorf("%s: body %s", name, *body)
		}
		srv2, _, body2 := capture(t, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
		blocks := []ContentBlock{{Type: "text", Text: text}, {Type: "tool_use", ID: "t", Name: "n", Input: map[string]any{"q": text}}}
		msgs := []Message{{Role: "assistant", Content: Content{Blocks: blocks}}}
		if _, err := AnthropicMessages(context.Background(), srv2.Client(), srv2.URL, "k", Options{Model: "m"}, "s", msgs, nil); err != nil {
			t.Fatal(err)
		}
		reply, _ := response.Marshal(Response{Content: blocks})
		for _, b := range [][]byte{*body2, reply} {
			if !json.Valid(b) || strings.Contains(string(b), `\ud83d`) || !strings.Contains(string(b), "\uFFFD") {
				t.Errorf("%s: %s", name, b)
			}
		}
	}
}

// the worker's path (zero Options) must not see reasoning: an empty reasoning-only length reply
// has to stay empty so IsEmptyTokenExhaustion triggers its retry.
func TestWorkerIgnoresReasoningContent(t *testing.T) {
	srv, _, _ := capture(t, `{"choices":[{"finish_reason":"length","message":{"content":null,"reasoning_content":"ran out"}}]}`)
	got, err := OpenAIChat(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", nil, nil)
	if err != nil || len(got.Content) != 0 || !IsEmptyTokenExhaustion(got) {
		t.Fatalf("err %v got %+v", err, got)
	}
}

// Claude 400s at round 2 unless the thinking blocks come back byte-identical and in order.
func TestClaudeReplaysThinkingWhole(t *testing.T) {
	g := loadAgentWire(t).ClaudeThinking[0]
	srv, _, _ := capture(t, string(g.Data))
	o := Options{Model: "m", KeepThinking: true}
	got, err := AnthropicMessages(context.Background(), srv.Client(), srv.URL, "k", o, "s", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	history := []Message{{Role: "user", Content: Content{Text: "go"}}, {Role: "assistant", Content: Content{Blocks: got.Content}}}
	srv2, _, body := capture(t, `{"content":[],"stop_reason":"end_turn"}`)
	if _, err := AnthropicMessages(context.Background(), srv2.Client(), srv2.URL, "k", o, "s", history, nil); err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Messages []struct{ Content json.RawMessage }
	}
	if err := json.Unmarshal(*body, &sent); err != nil {
		t.Fatal(err)
	}
	var sentBlocks []json.RawMessage
	if err := json.Unmarshal(sent.Messages[1].Content, &sentBlocks); err != nil {
		t.Fatal(err)
	}
	var orig struct{ Content []json.RawMessage }
	_ = json.Unmarshal(g.Data, &orig)
	// the API rejects an empty text block, so replay drops it (the one deliberate exception)
	var kept []json.RawMessage
	for _, b := range orig.Content {
		var blk struct{ Type, Text string }
		_ = json.Unmarshal(b, &blk)
		if blk.Type != "text" || blk.Text != "" {
			kept = append(kept, b)
		}
	}
	orig.Content = kept
	for i, want := range orig.Content {
		var w, h any
		_ = json.Unmarshal(want, &w)
		_ = json.Unmarshal(sentBlocks[i], &h)
		wb, _ := json.Marshal(w)
		hb, _ := json.Marshal(h)
		if string(wb) != string(hb) {
			t.Errorf("block %d: sent %s want %s", i, hb, wb)
		}
	}
	if len(sentBlocks) != len(orig.Content) {
		t.Errorf("sent %d blocks, want %d", len(sentBlocks), len(orig.Content))
	}
}
