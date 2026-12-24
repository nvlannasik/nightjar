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

var errNoDispatcher = fmt.Errorf("a private-llm backend needs the SQS dispatcher (BuildDeps.Dispatcher is nil)")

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
	// deps carries only HTTP, Dispatcher and Getenv: every other setting comes from cfg, so the
	// single-provider and router paths cannot read different ones.
	deps.DefaultMaxTokens, deps.Effort, deps.SQS = l.MaxTokens, l.Effort, l.SQS
	switch l.Provider {
	case "router":
		return newRouter(cfg, deps)
	case "claude":
		return single{scrub(backend.NewClaude(backend.ClaudeOptions{APIKey: l.ClaudeAPIKey, Model: l.ClaudeModel, MaxTokens: l.MaxTokens, Effort: l.Effort, HTTP: deps.HTTP}), l.ClaudeAPIKey, "", "")}, nil
	case "openai-compatible":
		return single{scrub(backend.NewOpenAI(backend.OpenAIOptions{BaseURL: l.OpenAIBaseURL, APIKey: l.OpenAIAPIKey, Model: l.OpenAIModel, MaxTokens: l.MaxTokens, HTTP: deps.HTTP}), l.OpenAIAPIKey, l.OpenAIBaseURL, "")}, nil
	case "private-llm":
		if deps.DirectOnly {
			return nil, ErrNoDirectBackend
		}
		if deps.Dispatcher == nil {
			return nil, errNoDispatcher
		}
		return single{scrub(backend.NewPrivate(deps.Dispatcher, l.SQS.RequestQueue, l.SQS.Timeout, l.MaxTokens), "", "", l.SQS.RequestQueue)}, nil
	}
	return nil, fmt.Errorf(`LLM_PROVIDER="%s" is not a known provider (claude, openai-compatible, private-llm, router)`, l.Provider)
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
	if deps.DirectOnly {
		d, err := reg.Direct()
		if err != nil {
			return nil, err
		}
		reg = &d
	}
	for _, b := range reg.Backends {
		if b.Kind == KindPrivate && deps.Dispatcher == nil {
			return nil, fmt.Errorf("backend %q: %w", b.Name, errNoDispatcher)
		}
	}
	// name -> configured model, so each response is attributed to the model that answered
	models := make(map[string]string, len(reg.Backends))
	for _, s := range reg.Backends {
		models[s.Name] = s.Model
	}
	h := NewHealth(cfg.LLM.RouterFailureThreshold, cfg.LLM.RouterCooloff, time.Now)
	return NewRouter(BuildBackends(reg.Backends, deps), reg.Heavy, reg.Light, models, h, cfg.LLM.RouterDescend)
}
