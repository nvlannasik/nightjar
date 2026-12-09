package backend

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// OpenAIOptions configures an OpenAI-compatible backend.
type OpenAIOptions struct {
	BaseURL, APIKey, Model string
	MaxTokens              int
	HTTP                   *http.Client
}

// OpenAI talks to a chat-completions endpoint. o-series / gpt-5 reject `max_tokens` while vLLM,
// DeepSeek and OpenRouter only know it, and nothing says which family we are on, so it sends
// max_tokens and lets the 400 teach it: one wasted request per backend per process.
type OpenAI struct {
	o          OpenAIOptions
	completion atomic.Bool // true once the backend asked for max_completion_tokens
}

func NewOpenAI(o OpenAIOptions) *OpenAI { return &OpenAI{o: o} }

func (c *OpenAI) MaxTokens() int { return c.o.MaxTokens }
func (c *OpenAI) Model() string  { return c.o.Model }

// wantsMaxCompletionTokens keys on the parameter name, not the sentence around it, and only on a 400.
func wantsMaxCompletionTokens(err error) bool {
	var he *wire.HTTPError
	return errors.As(err, &he) && he.Status == http.StatusBadRequest && strings.Contains(he.Body, "max_completion_tokens")
}

func (c *OpenAI) call(ctx context.Context, completion bool, msgs []wire.Message, tools []wire.ToolDefinition, system string) (wire.Response, error) {
	o := wire.Options{Model: c.o.Model, MaxTokens: c.o.MaxTokens, KeepReasoning: true, UseMaxCompletionTokens: completion}
	return wire.OpenAIChat(ctx, c.o.HTTP, c.o.BaseURL, c.o.APIKey, o, system, msgs, tools)
}

func (c *OpenAI) Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (wire.Response, error) {
	sent := c.completion.Load()
	r, err := c.call(ctx, sent, msgs, tools, system)
	// Retry only on the one error that says what to change, and only if this call sent max_tokens;
	// otherwise a real 400 would hide behind a duplicate request.
	if err == nil || sent || !wantsMaxCompletionTokens(err) {
		return r, err
	}
	if c.completion.CompareAndSwap(false, true) {
		slog.Info(c.o.Model + " rejects max_tokens — switching this backend to max_completion_tokens")
	}
	return c.call(ctx, true, msgs, tools, system)
}
