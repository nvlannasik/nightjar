package backend

import (
	"context"
	"net/http"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

const defaultClaudeBaseURL = "https://api.anthropic.com"

// anthropicSDKRetries is the Anthropic SDK's default retry count, which the TS agent relied on.
const anthropicSDKRetries = 2

// ClaudeOptions configures a Claude backend. Effort empty sends no output_config.
type ClaudeOptions struct {
	APIKey, Model, Effort, BaseURL string
	MaxTokens                      int
	HTTP                           *http.Client
}

// Claude talks to the Messages API with prompt caching and thinking blocks kept whole.
type Claude struct {
	o       ClaudeOptions
	baseURL string
}

func NewClaude(o ClaudeOptions) *Claude {
	c := &Claude{o: o, baseURL: o.BaseURL}
	if c.baseURL == "" {
		c.baseURL = defaultClaudeBaseURL
	}
	return c
}

func (c *Claude) MaxTokens() int { return c.o.MaxTokens }
func (c *Claude) Model() string  { return c.o.Model }

func (c *Claude) Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (wire.Response, error) {
	o := wire.Options{Model: c.o.Model, MaxTokens: c.o.MaxTokens, PromptCache: true, KeepThinking: true, Effort: c.o.Effort, AnthropicRetries: anthropicSDKRetries}
	return wire.AnthropicMessages(ctx, c.o.HTTP, c.baseURL, c.o.APIKey, o, system, msgs, tools)
}

// Effort is the configured effort ("" sends none).
func (c *Claude) Effort() string { return c.o.Effort }
