package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/response"
)

func optionsFromEnv(t *testing.T, env map[string]string, maxTokens int) Options {
	t.Helper()
	o := Options{Model: "private-model", MaxTokens: maxTokens}
	for k, v := range env {
		switch k {
		case "LLM_SEED":
			n, _ := strconv.Atoi(v)
			o.Seed = &n
		case "LLM_TEMPERATURE":
			f, _ := strconv.ParseFloat(v, 64)
			o.Temperature = &f
		case "LLM_TOP_P":
			f, _ := strconv.ParseFloat(v, 64)
			o.TopP = &f
		case "LLM_REASONING_EFFORT":
			o.ReasoningEffort = v
		case "LLM_USE_MAX_COMPLETION_TOKENS":
			o.UseMaxCompletionTokens = v == "true"
		}
	}
	return o
}

// capture serves reply and records the request path, headers and body.
func capture(t *testing.T, reply string) (*httptest.Server, *http.Request, *[]byte) {
	t.Helper()
	var req http.Request
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req = *r.Clone(context.Background())
		body, _ = io.ReadAll(r.Body)
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, &req, &body
}

// a tool round-trip must never reach the model as stringified JSON — that is what made a small
// model echo `[{"type":"tool_use",...}]` back as its answer.
func TestToOpenAINeverStringifiesBlocks(t *testing.T) {
	msgs := []Message{
		{Role: "user", Content: Content{Text: "investigate"}},
		{Role: "assistant", Content: Content{Blocks: []ContentBlock{
			{Type: "text", Text: "checking pods"},
			{Type: "tool_use", ID: "call_1", Name: "k8s_list_pods", Input: map[string]any{"namespace": "sarang-tani"}},
		}}},
		{Role: "user", Content: Content{Blocks: []ContentBlock{{Type: "tool_result", ToolUseID: "call_1", Content: "no pods"}}}},
	}
	out := ToOpenAIMessages("sys", msgs)
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"role":"system","content":"sys"},{"role":"user","content":"investigate"},` +
		`{"role":"assistant","content":"checking pods","tool_calls":[{"id":"call_1","type":"function","function":{"name":"k8s_list_pods","arguments":"{\"namespace\":\"sarang-tani\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"no pods"}]`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	for _, m := range out {
		if strings.Contains(m.Content, `"type":"tool_use"`) || strings.Contains(m.Content, `"type":"tool_result"`) {
			t.Errorf("a block was flattened into text: %q", m.Content)
		}
	}
	if strings.Contains(string(b), `\"type\"`) {
		t.Error("nested JSON anywhere")
	}
}

func TestToolResultsComeBeforeNewUserText(t *testing.T) {
	out := ToOpenAIMessages("", []Message{{Role: "user", Content: Content{Blocks: []ContentBlock{
		{Type: "text", Text: "the label is app.kubernetes.io/name"},
		{Type: "tool_result", ToolUseID: "call_1", Content: "no pods"},
	}}}})
	if len(out) != 3 || out[1].Role != "tool" || out[2].Role != "user" {
		t.Errorf("roles: %+v", out)
	}
}

func TestToOpenAILikeTS(t *testing.T) {
	for _, c := range loadGolden(t).ToOpenAI {
		t.Run(c.Name, func(t *testing.T) {
			out := ToOpenAIMessages("", c.Messages)[1:] // [0] is the system message
			b, _ := json.Marshal(out)
			sameJSON(t, b, c.Expected)
		})
	}
}

func TestOpenAIRequestBodyLikeTS(t *testing.T) {
	for _, c := range loadGolden(t).OpenAIRequest {
		t.Run(c.Name, func(t *testing.T) {
			srv, req, body := capture(t, `{"choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}`)
			o := optionsFromEnv(t, c.Env, c.MaxTokens)
			if _, err := OpenAIChat(context.Background(), srv.Client(), srv.URL+"/v1", "sk-test", o, c.System, c.Messages, c.Tools); err != nil {
				t.Fatal(err)
			}
			if req.URL.Path != c.Seen.Path || req.Header.Get("Authorization") != *c.Seen.Auth {
				t.Errorf("path %q auth %q", req.URL.Path, req.Header.Get("Authorization"))
			}
			if req.Header.Get("Content-Type") != "application/json" {
				t.Errorf("content-type %q", req.Header.Get("Content-Type"))
			}
			sameJSON(t, *body, c.Seen.Body)
		})
	}
}

func TestOpenAIResponseMappingLikeTS(t *testing.T) {
	for _, c := range loadGolden(t).OpenAIResponse {
		t.Run(c.Name, func(t *testing.T) {
			srv, _, _ := capture(t, string(c.Reply))
			got, err := OpenAIChat(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m", MaxTokens: 10}, "s", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := response.Marshal(got)
			if string(b) != c.ExpectedJSON { // byte-exact: it goes back to the agent over SQS
				t.Errorf("got  %s\nwant %s", b, c.ExpectedJSON)
			}
		})
	}
}

func TestOpenAIErrorCarriesStatusAndBodyNotKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		_, _ = io.WriteString(w, "unsupported parameter: max_tokens")
	}))
	defer srv.Close()
	_, err := OpenAIChat(context.Background(), srv.Client(), srv.URL, "sk-secret", Options{Model: "m"}, "s", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "unsupported parameter") || strings.Contains(err.Error(), "sk-secret") {
		t.Errorf("err = %v", err)
	}
}

func TestOpenAINoChoicesIsAnError(t *testing.T) {
	srv, _, _ := capture(t, `{"choices":[]}`)
	if _, err := OpenAIChat(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", nil, nil); err == nil {
		t.Error("want an error for a response with no choices")
	}
}

func TestIsEmptyTokenExhaustion(t *testing.T) {
	text := []ContentBlock{{Type: "text", Text: "partial..."}}
	for _, c := range []struct {
		name string
		r    Response
		want bool
	}{
		{"empty content + max_tokens triggers the retry", Response{Content: []ContentBlock{}, StopReason: "max_tokens"}, true},
		{"nil content + max_tokens", Response{StopReason: "max_tokens"}, true},
		{"a partial answer is NOT retried", Response{Content: text, StopReason: "max_tokens"}, false},
		{"end_turn", Response{Content: text, StopReason: "end_turn"}, false},
		{"tool_use", Response{Content: []ContentBlock{{Type: "tool_use", ID: "1", Name: "t"}}, StopReason: "tool_use"}, false},
	} {
		if got := IsEmptyTokenExhaustion(c.r); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}
