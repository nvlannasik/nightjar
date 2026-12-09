package llm

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/response"
)

// OpenAIMessage is one chat message in OpenAI's shape. A tool-result block becomes a
// role:"tool" message and a tool_use block a tool_calls entry — blocks are never serialised into
// Content (a small model imitates stringified blocks and answers with that JSON).
type OpenAIMessage struct {
	Role       string
	Content    string
	ToolCalls  []OpenAIToolCall
	ToolCallID string // role "tool" only
	// Reasoning is a thinking model's chain of thought, echoed back as reasoning_content
	// (DeepSeek's thinking mode 400s on a follow-up that drops it). Assistant turns only.
	Reasoning string
}

// OpenAIToolCall is one assistant tool call; Arguments is the input as a JSON string.
type OpenAIToolCall struct {
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function OpenAIToolFunction `json:"function"`
}

// OpenAIToolFunction is the function half of a tool call.
type OpenAIToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// MarshalJSON writes tool_call_id (even when empty) only on role "tool", tool_calls only when set.
func (m OpenAIMessage) MarshalJSON() ([]byte, error) {
	if m.Role == "tool" {
		return response.Marshal(struct {
			Role       string `json:"role"`
			ToolCallID string `json:"tool_call_id"`
			Content    string `json:"content"`
		}{m.Role, m.ToolCallID, m.Content})
	}
	return response.Marshal(struct {
		Role      string           `json:"role"`
		Content   string           `json:"content"`
		Reasoning string           `json:"reasoning_content,omitempty"`
		ToolCalls []OpenAIToolCall `json:"tool_calls,omitempty"`
	}{m.Role, m.Content, m.Reasoning, m.ToolCalls})
}

// ToOpenAIMessages translates the agent's Anthropic-shaped turns for an OpenAI-compatible
// backend, system prompt first. Same behaviour as the worker's toOpenAIMessages.
func ToOpenAIMessages(system string, msgs []Message) []OpenAIMessage {
	out := []OpenAIMessage{{Role: "system", Content: system}}
	for _, m := range msgs {
		if m.Content.Blocks == nil {
			out = append(out, OpenAIMessage{Role: m.Role, Content: m.Content.Text})
			continue
		}
		text := joinText(m.Content.Blocks)
		if m.Role == "assistant" {
			out = append(out, OpenAIMessage{Role: "assistant", Content: text, ToolCalls: toolCalls(m.Content.Blocks), Reasoning: firstReasoning(m.Content.Blocks)})
			continue
		}
		// user turn: tool results come FIRST — OpenAI requires every tool message to follow the
		// assistant turn that requested it, before any new user text
		for _, b := range m.Content.Blocks {
			if b.Type == "tool_result" {
				out = append(out, OpenAIMessage{Role: "tool", ToolCallID: b.ToolUseID, Content: b.Content})
			}
		}
		if text != "" {
			out = append(out, OpenAIMessage{Role: "user", Content: text})
		}
	}
	return out
}

func firstReasoning(blocks []ContentBlock) string {
	for _, b := range blocks {
		if b.Reasoning != "" {
			return b.Reasoning
		}
	}
	return ""
}

func joinText(blocks []ContentBlock) string {
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func toolCalls(blocks []ContentBlock) []OpenAIToolCall {
	var calls []OpenAIToolCall
	for _, b := range blocks {
		if b.Type != "tool_use" {
			continue
		}
		in := b.Input
		if in == nil {
			in = map[string]any{}
		}
		args, _ := response.Marshal(in) // a map[string]any decoded from JSON always marshals
		calls = append(calls, OpenAIToolCall{ID: b.ID, Type: "function", Function: OpenAIToolFunction{Name: b.Name, Arguments: string(args)}})
	}
	return calls
}

// openAIRetries matches the openai SDK default (maxRetries 2) the TS worker relied on; the TS
// anthropic path is a plain fetch and does not retry.
const openAIRetries = 2

type openAITool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	} `json:"function"`
}

type chatBody struct {
	Model               string          `json:"model"`
	MaxTokens           *int            `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int            `json:"max_completion_tokens,omitempty"`
	ReasoningEffort     string          `json:"reasoning_effort,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	TopP                *float64        `json:"top_p,omitempty"`
	Seed                *int            `json:"seed,omitempty"`
	Stream              bool            `json:"stream"`
	Messages            []OpenAIMessage `json:"messages"`
	Tools               []openAITool    `json:"tools,omitempty"` // omitted, not [] — some backends reject an empty array
}

func buildChatBody(o Options, system string, msgs []Message, tools []ToolDefinition) chatBody {
	b := chatBody{
		Model: o.Model, ReasoningEffort: o.ReasoningEffort, Temperature: o.Temperature, TopP: o.TopP, Seed: o.Seed,
		Messages: ToOpenAIMessages(system, msgs),
	}
	if o.UseMaxCompletionTokens {
		b.MaxCompletionTokens = &o.MaxTokens
	} else {
		b.MaxTokens = &o.MaxTokens
	}
	for _, t := range tools {
		var ot openAITool
		ot.Type = "function"
		ot.Function.Name, ot.Function.Description, ot.Function.Parameters = t.Name, t.Description, t.InputSchema
		b.Tools = append(b.Tools, ot)
	}
	return b
}

type chatResponse struct {
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Content          string `json:"content"`
			ReasoningContent any    `json:"reasoning_content"` // not in the OpenAI spec; a string from thinking models
			ToolCalls        []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
}

// OpenAIChat calls {baseURL}/chat/completions on an OpenAI-compatible backend. hc is the caller's
// HTTP client (tracing, proxies); nil means http.DefaultClient. A non-2xx is an error carrying
// the backend's reason. Retrying on empty token exhaustion is the caller's job.
func OpenAIChat(ctx context.Context, hc *http.Client, baseURL, apiKey string, o Options, system string, msgs []Message, tools []ToolDefinition) (Response, error) {
	headers := map[string]string{}
	if apiKey != "" {
		headers["Authorization"] = "Bearer " + apiKey
	}
	url := strings.TrimRight(baseURL, "/") + "/chat/completions"
	data, err := postJSON(ctx, hc, "OpenAI API", url, headers, buildChatBody(o, system, msgs, tools), openAIRetries)
	if err != nil {
		return Response{}, err
	}
	var cr chatResponse
	if err := json.Unmarshal(data, &cr); err != nil {
		return Response{}, errors.New("OpenAI API: response is not JSON: " + err.Error())
	}
	if len(cr.Choices) == 0 {
		return Response{}, errors.New("OpenAI API: response has no choices")
	}
	return fromChat(cr, o.KeepReasoning), nil
}

func fromChat(cr chatResponse, keepReasoning bool) Response {
	choice := cr.Choices[0]
	content := []ContentBlock{}
	// kept on the text block so it travels with the assistant turn it belongs to; a turn with only
	// reasoning (the budget ran out mid-thought) still gets its block
	reasoning, _ := choice.Message.ReasoningContent.(string)
	if !keepReasoning {
		reasoning = "" // the worker: a reasoning-only length reply must stay empty so it is retried
	}
	if choice.Message.Content != "" || reasoning != "" {
		content = append(content, ContentBlock{Type: "text", Text: choice.Message.Content, Reasoning: reasoning})
	}
	for _, tc := range choice.Message.ToolCalls {
		if tc.Type != "function" {
			continue
		}
		// Small models emit malformed argument JSON regularly. Keep the block (dropping it breaks
		// tool_use/tool_result pairing) with empty args — the tool's own schema validation then
		// tells the model what it got wrong, and it retries.
		input := map[string]any{}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &input); err != nil {
			slog.Warn("malformed tool arguments from the model", "tool", tc.Function.Name, "arguments", truncateRunes(tc.Function.Arguments, 200))
			input = map[string]any{}
		}
		content = append(content, ContentBlock{Type: "tool_use", ID: tc.ID, Name: tc.Function.Name, Input: input})
	}
	// "length" = cut off by the token limit — surfaced, not disguised as a clean end_turn
	stop := "end_turn"
	switch choice.FinishReason {
	case "tool_calls":
		stop = "tool_use"
	case "length":
		stop = "max_tokens"
	}
	return Response{Content: content, StopReason: stop, Usage: &TokenUsage{
		InputTokens: cr.Usage.PromptTokens, OutputTokens: cr.Usage.CompletionTokens,
		// server-side prefix caching: real numbers, not a hardcoded 0; there is no write step
		CacheReadTokens: cr.Usage.PromptTokensDetails.CachedTokens, CacheCreationTokens: 0,
	}}
}
