package llm

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/llm/backend"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// single adapts one backend to Client: a single provider leaves the attribution empty.
type single struct{ b backend.Backend }

func (s single) Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (Response, error) {
	res, err := s.b.Chat(ctx, msgs, tools, system)
	return Response{Response: res}, err
}

// NewClient is the client every caller gets (TS createLLMClient): masked unless
// LLM_MASK_IDENTIFIERS=false. It runs at boot, so a bad provider or registry stops the pod rather
// than the first alert of the day. The shared SQS dispatcher comes in through deps and is shut down
// by its owner, not here.
func NewClient(cfg config.Config, deps BuildDeps) (Client, error) {
	c, err := newUnmasked(cfg, deps)
	if err != nil {
		return nil, err
	}
	if cfg.MaskIdentifiers {
		return Masking(c), nil
	}
	return c, nil
}

func newUnmasked(cfg config.Config, deps BuildDeps) (Client, error) {
	l := cfg.LLM
	if deps.DefaultMaxTokens == 0 {
		deps.DefaultMaxTokens = l.MaxTokens
	}
	if deps.Effort == "" {
		deps.Effort = l.Effort
	}
	if deps.SQS == (config.LLMSQS{}) {
		deps.SQS = l.SQS
	}
	switch l.Provider {
	case "router":
		return newRouter(cfg, deps)
	case "claude":
		return single{scrub(backend.NewClaude(backend.ClaudeOptions{APIKey: l.ClaudeAPIKey, Model: l.ClaudeModel, MaxTokens: l.MaxTokens, Effort: l.Effort, HTTP: deps.HTTP}), l.ClaudeAPIKey, "", "")}, nil
	case "openai-compatible":
		return single{scrub(backend.NewOpenAI(backend.OpenAIOptions{BaseURL: l.OpenAIBaseURL, APIKey: l.OpenAIAPIKey, Model: l.OpenAIModel, MaxTokens: l.MaxTokens, HTTP: deps.HTTP}), l.OpenAIAPIKey, l.OpenAIBaseURL, "")}, nil
	case "private-llm":
		return single{scrub(backend.NewPrivate(deps.Dispatcher, l.SQS.RequestQueue, l.SQS.Timeout, l.MaxTokens), "", "", l.SQS.RequestQueue)}, nil
	}
	return nil, fmt.Errorf("LLM_PROVIDER=%q is not a known provider (claude, openai-compatible, private-llm, router)", l.Provider)
}

func newRouter(cfg config.Config, deps BuildDeps) (Client, error) {
	getenv := deps.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	reg, err := RouterRegistry(cfg.LLM.Provider, getenv)
	if err != nil {
		return nil, err
	}
	// name -> configured model, so each response is attributed to the model that answered
	models := make(map[string]string, len(reg.Backends))
	for _, s := range reg.Backends {
		models[s.Name] = s.Model
	}
	h := NewHealth(cfg.LLM.RouterFailureThreshold, cfg.LLM.RouterCooloff, time.Now)
	return NewRouter(BuildBackends(reg.Backends, deps), reg.Heavy, reg.Light, models, h, cfg.LLM.RouterDescend)
}
