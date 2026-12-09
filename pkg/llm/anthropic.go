package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// anthropicVersion is the Messages API version header.
const anthropicVersion = "2023-06-01"

// There is no toAnthropicMessages counterpart to ToOpenAIMessages on purpose: the agent's wire
// format IS Anthropic's, so blocks go out as they came in. They are still rebuilt field by field,
// because ContentBlock is one loose union of three shapes and the API rejects unknown keys.

type anthropicText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type anthropicToolUse struct {
	Type  string         `json:"type"`
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

type anthropicToolResult struct {
	Type      string `json:"type"`
	ToolUseID string `json:"tool_use_id"`
	Content   string `json:"content"`
}

// toAnthropicContent returns the string, or the block array (never nil, so it marshals as []).
// An empty text block is dropped — the API rejects it — but a tool block never is, which would
// break tool_use/tool_result pairing.
func toAnthropicContent(c Content) any { return anthropicContent(c, false) }

type anthropicThinking struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking"`
	Signature string `json:"signature"`
}

type anthropicRedacted struct {
	Type string `json:"type"`
	Data string `json:"data"`
}

// anthropicContent is toAnthropicContent; with keepThinking the agent's thinking and
// redacted_thinking blocks ride back whole and in order (Claude 400s on a replay that drops or
// alters them). Without it (the worker, TS parity) they fall through as before.
func anthropicContent(c Content, keepThinking bool) any {
	if c.Blocks == nil {
		return c.Text
	}
	out := []any{}
	for _, b := range c.Blocks {
		switch b.Type {
		case "text":
			if b.Text != "" {
				out = append(out, anthropicText{"text", b.Text})
			}
		case "thinking", "redacted_thinking":
			if !keepThinking {
				out = append(out, anthropicToolResult{"tool_result", b.ToolUseID, b.Content})
			} else if b.Type == "thinking" {
				out = append(out, anthropicThinking{"thinking", b.Thinking, b.Signature})
			} else {
				out = append(out, anthropicRedacted{"redacted_thinking", b.Data})
			}
		case "tool_use":
			in := b.Input
			if in == nil {
				in = map[string]any{}
			}
			out = append(out, anthropicToolUse{"tool_use", b.ID, b.Name, in})
		default:
			out = append(out, anthropicToolResult{"tool_result", b.ToolUseID, b.Content})
		}
	}
	return out
}

// MessagesEndpoint accepts a base URL with or without a trailing /v1 (LLM_BASE_URL is shared with
// the OpenAI path, where it conventionally ends in /v1) and returns the /v1/messages URL.
func MessagesEndpoint(baseURL string) string {
	base := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/messages"
	}
	return base + "/v1/messages"
}

type anthropicMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type anthropicTool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"input_schema,omitempty"`
	CacheControl *cacheControl   `json:"cache_control,omitempty"`
}

type cacheControl struct {
	Type string `json:"type"`
}

type systemBlock struct {
	Type         string       `json:"type"`
	Text         string       `json:"text"`
	CacheControl cacheControl `json:"cache_control"`
}

type outputConfig struct {
	Effort string `json:"effort"`
}

// anthropicBody omits seed and reasoning_effort on purpose: neither exists in this API and an
// unknown top-level field is a 400.
type anthropicBody struct {
	Model       string             `json:"model"`
	MaxTokens   int                `json:"max_tokens"`
	Output      *outputConfig      `json:"output_config,omitempty"`
	System      any                `json:"system"` // a string, or one cached block under PromptCache
	Tools       []anthropicTool    `json:"tools,omitempty"`
	Messages    []anthropicMessage `json:"messages"`
	Temperature *float64           `json:"temperature,omitempty"`
	TopP        *float64           `json:"top_p,omitempty"`
}

type anthropicResponse struct {
	Content []struct {
		Type  string         `json:"type"`
		Text  string         `json:"text"`
		ID    string         `json:"id"`
		Name  string         `json:"name"`
		Input map[string]any `json:"input"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

// AnthropicMessages calls the Messages API (LLM_API_FORMAT=anthropic) with the agent's blocks
// untranslated: system is a top-level field, tools use input_schema, auth is x-api-key.
func AnthropicMessages(ctx context.Context, hc *http.Client, baseURL, apiKey string, o Options, system string, msgs []Message, tools []ToolDefinition) (Response, error) {
	body := anthropicBody{Model: o.Model, MaxTokens: o.MaxTokens, System: any(system), Temperature: o.Temperature, TopP: o.TopP, Messages: []anthropicMessage{}}
	for _, m := range msgs {
		body.Messages = append(body.Messages, anthropicMessage{m.Role, anthropicContent(m.Content, o.KeepThinking)})
	}
	for _, t := range tools {
		body.Tools = append(body.Tools, anthropicTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	if o.Effort != "" {
		body.Output = &outputConfig{Effort: o.Effort}
	}
	if o.PromptCache {
		body.System = []systemBlock{{"text", system, cacheControl{"ephemeral"}}}
		if n := len(body.Tools); n > 0 {
			body.Tools[n-1].CacheControl = &cacheControl{"ephemeral"}
		}
	}
	headers := map[string]string{"x-api-key": apiKey, "anthropic-version": anthropicVersion}
	data, err := postJSON(ctx, hc, "Anthropic API", MessagesEndpoint(baseURL), headers, body, o.AnthropicRetries)
	if err != nil {
		return Response{}, err
	}
	var ar anthropicResponse
	if err := json.Unmarshal(data, &ar); err != nil {
		return Response{}, errors.New("Anthropic API: response is not JSON: " + err.Error())
	}
	if o.KeepThinking {
		return fromAnthropicWhole(data, ar)
	}
	return fromAnthropic(ar), nil
}

// fromAnthropicWhole keeps response.content as it came: thinking and redacted_thinking blocks
// (the next request must replay them byte-identical), empty text blocks, and order.
func fromAnthropicWhole(data []byte, ar anthropicResponse) (Response, error) {
	var w struct {
		Content []ContentBlock `json:"content"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return Response{}, errors.New("Anthropic API: response is not JSON: " + err.Error())
	}
	r := fromAnthropic(ar)
	r.Content = w.Content
	if r.Content == nil {
		r.Content = []ContentBlock{}
	}
	return r, nil
}

func fromAnthropic(ar anthropicResponse) Response {
	content := []ContentBlock{}
	for _, b := range ar.Content {
		// thinking / redacted_thinking blocks are not part of the answer
		switch {
		case b.Type == "text" && b.Text != "":
			content = append(content, ContentBlock{Type: "text", Text: b.Text})
		case b.Type == "tool_use":
			content = append(content, ContentBlock{Type: "tool_use", ID: b.ID, Name: b.Name, Input: b.Input})
		}
	}
	// stop_sequence / pause_turn / refusal are neither a token-limit nor a tool signal: end_turn
	stop := "end_turn"
	if ar.StopReason == "tool_use" || ar.StopReason == "max_tokens" {
		stop = ar.StopReason
	}
	u := ar.Usage
	return Response{Content: content, StopReason: stop, Usage: &TokenUsage{
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadInputTokens, CacheCreationTokens: u.CacheCreationInputTokens,
	}}
}
