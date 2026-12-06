package llm

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsllm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// Config is the LLM_* part of the worker's environment (src/config.ts).
type Config struct {
	APIFormat string // openai | anthropic | agent-builder
	BaseURL   string // the /v1 base; the full run endpoint for agent-builder
	APIKey    string
	Options   wire.Options
}

// ConfigFromEnv reads LLM_* with the TS defaults (format openai, key "none", 8096 tokens).
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	or := func(k, d string) string {
		if v := getenv(k); v != "" {
			return v
		}
		return d
	}
	c := Config{APIFormat: or("LLM_API_FORMAT", "openai"), BaseURL: getenv("LLM_BASE_URL"), APIKey: or("LLM_API_KEY", "none")}
	c.Options = wire.Options{Model: getenv("LLM_MODEL"), ReasoningEffort: getenv("LLM_REASONING_EFFORT"), UseMaxCompletionTokens: getenv("LLM_USE_MAX_COMPLETION_TOKENS") == "true"}
	var err error
	if c.Options.MaxTokens, err = strconv.Atoi(or("LLM_MAX_TOKENS", "8096")); err != nil {
		return c, fmt.Errorf("LLM_MAX_TOKENS: %w", err)
	}
	if v := getenv("LLM_TEMPERATURE"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return c, fmt.Errorf("LLM_TEMPERATURE: %w", err)
		}
		c.Options.Temperature = &f
	}
	if v := getenv("LLM_TOP_P"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return c, fmt.Errorf("LLM_TOP_P: %w", err)
		}
		c.Options.TopP = &f
	}
	if v := getenv("LLM_SEED"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return c, fmt.Errorf("LLM_SEED: %w", err)
		}
		c.Options.Seed = &n
	}
	return c, nil
}

// Bridge turns one LLM request into one reply, whatever the backend's wire format.
type Bridge struct {
	cfg Config
	hc  *http.Client
}

// NewBridge refuses an unknown LLM_API_FORMAT so a typo stops the pod at boot, not the first
// alert of the day (assertApiFormat).
func NewBridge(cfg Config, hc *http.Client) (*Bridge, error) {
	switch cfg.APIFormat {
	case "openai", "anthropic", "agent-builder":
	default:
		return nil, fmt.Errorf("LLM_API_FORMAT=%q is not a known format (openai, anthropic, agent-builder)", cfg.APIFormat)
	}
	if cfg.BaseURL == "" {
		return nil, fmt.Errorf("LLM_BASE_URL is required")
	}
	if cfg.Options.Model == "" && cfg.APIFormat != "agent-builder" { // the flow owns the model there
		return nil, fmt.Errorf("LLM_MODEL is required for LLM_API_FORMAT=%s", cfg.APIFormat)
	}
	slog.Info("llm api format", "format", cfg.APIFormat, "model", cfg.Options.Model)
	return &Bridge{cfg: cfg, hc: hc}, nil
}

// Handle never panics and never returns an unusable reply: a failed call becomes {requestId, error}
// with the error text as is (the agent's failure classifier keys on its status number). The
// caller (SQS loop) owns the DLQ copy and the publish.
func (b *Bridge) Handle(ctx context.Context, req sqsllm.Request) (reply sqsllm.Response) {
	reply.RequestID = req.RequestID
	defer func() {
		if p := recover(); p != nil {
			reply = sqsllm.Response{RequestID: req.RequestID, Error: fmt.Sprint("llm bridge panic: ", p)}
		}
	}()
	res, err := b.call(ctx, req)
	if err != nil {
		reply.Error = err.Error()
		return reply
	}
	reply.Response = &res
	return reply
}

// call is callLLM: one request, and one retry with double the budget when reasoning ate the whole
// output budget and nothing came back (a partial answer is never retried).
func (b *Bridge) call(ctx context.Context, req sqsllm.Request) (wire.Response, error) {
	o := b.cfg.Options
	res, err := b.once(ctx, req, o)
	if err != nil || !wire.IsEmptyTokenExhaustion(res) {
		return res, err
	}
	slog.Warn("empty response: reasoning consumed the whole token budget, retrying once with 2x", "tokens", o.MaxTokens, "requestId", req.RequestID)
	o.MaxTokens *= 2
	return b.once(ctx, req, o)
}

func (b *Bridge) once(ctx context.Context, req sqsllm.Request, o wire.Options) (wire.Response, error) {
	switch b.cfg.APIFormat {
	case "anthropic":
		return wire.AnthropicMessages(ctx, b.hc, b.cfg.BaseURL, b.cfg.APIKey, o, req.SystemPrompt, req.Messages, req.Tools)
	case "agent-builder": // the envelope has no token budget, so the retry above never triggers here
		return AgentBuilderCall(ctx, b.hc, b.cfg.BaseURL, b.cfg.APIKey, req.TraceID, req.SystemPrompt, req.Messages, req.Tools)
	default:
		return wire.OpenAIChat(ctx, b.hc, b.cfg.BaseURL, b.cfg.APIKey, o, req.SystemPrompt, req.Messages, req.Tools)
	}
}
