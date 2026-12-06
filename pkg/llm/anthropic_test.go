package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/response"
)

func TestMessagesEndpoint(t *testing.T) {
	for _, c := range loadGolden(t).Endpoint {
		if got := MessagesEndpoint(c.In); got != c.Out {
			t.Errorf("%q: got %q want %q", c.In, got, c.Out)
		}
	}
}

func TestToAnthropicContentLikeTS(t *testing.T) {
	for _, c := range loadGolden(t).AnthropicContent {
		t.Run(c.Name, func(t *testing.T) {
			b, _ := json.Marshal(toAnthropicContent(c.Content))
			sameJSON(t, b, c.Expected)
		})
	}
}

func TestToAnthropicContentKeepsToolBlocksAndStringContent(t *testing.T) {
	if got := toAnthropicContent(Content{Text: "investigate"}); got != "investigate" {
		t.Errorf("string content became %v", got)
	}
	b, _ := json.Marshal(toAnthropicContent(Content{Blocks: []ContentBlock{
		{Type: "text", Text: ""}, {Type: "tool_use", ID: "toolu_1", Name: "t"},
	}}))
	if string(b) != `[{"type":"tool_use","id":"toolu_1","name":"t","input":{}}]` {
		t.Errorf("got %s", b)
	}
}

func TestAnthropicResponseMappingLikeTS(t *testing.T) {
	for _, c := range loadGolden(t).AnthropicResponse {
		t.Run(c.Name, func(t *testing.T) {
			srv, _, _ := capture(t, string(c.Data))
			got, err := AnthropicMessages(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m", MaxTokens: 10}, "s", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := response.Marshal(got)
			if string(b) != c.ExpectedJSON {
				t.Errorf("got  %s\nwant %s", b, c.ExpectedJSON)
			}
		})
	}
}

// the agent's blocks ARE Anthropic blocks: system and messages go out as they came in.
func TestAnthropicSendsBlocksVerbatim(t *testing.T) {
	for _, c := range loadGolden(t).AnthropicRequest {
		t.Run(c.Name, func(t *testing.T) {
			srv, req, body := capture(t, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
			o := optionsFromEnv(t, c.Env, c.MaxTokens)
			got, err := AnthropicMessages(context.Background(), srv.Client(), srv.URL, "sk-test", o, c.System, c.Messages, c.Tools)
			if err != nil {
				t.Fatal(err)
			}
			if req.URL.Path != c.Seen.Path || req.Header.Get("x-api-key") != *c.Seen.XKey ||
				req.Header.Get("anthropic-version") != *c.Seen.Ver || req.Header.Get("Authorization") != "" {
				t.Errorf("path %q headers %v", req.URL.Path, req.Header)
			}
			sameJSON(t, *body, c.Seen.Body)
			if b, _ := response.Marshal(got); string(b) != c.ExpectedJSON {
				t.Errorf("result %s want %s", b, c.ExpectedJSON)
			}
		})
	}
}

func TestAnthropicEndpointWithV1Base(t *testing.T) {
	srv, req, _ := capture(t, `{}`)
	if _, err := AnthropicMessages(context.Background(), srv.Client(), srv.URL+"/v1/", "k", Options{Model: "m"}, "s", nil, nil); err != nil {
		t.Fatal(err)
	}
	if req.URL.Path != "/v1/messages" {
		t.Errorf("path %q", req.URL.Path)
	}
}

func TestAnthropicNon2xxCarriesBackendReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"error":"invalid x-api-key"}`)
	}))
	defer srv.Close()
	_, err := AnthropicMessages(context.Background(), srv.Client(), srv.URL, "sk-secret", Options{Model: "m"}, "s", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "Anthropic API 401") || !strings.Contains(err.Error(), "invalid x-api-key") || strings.Contains(err.Error(), "sk-secret") {
		t.Errorf("err = %v", err)
	}
}

func TestAnthropicClosedServerIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	if _, err := AnthropicMessages(context.Background(), srv.Client(), srv.URL, "k", Options{Model: "m"}, "s", nil, nil); err == nil {
		t.Error("want an error")
	}
}
