package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

type hostRecorder struct {
	mu    sync.Mutex
	hosts []string
}

func (h *hostRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	h.mu.Lock()
	h.hosts = append(h.hosts, r.URL.Host)
	h.mu.Unlock()
	body := `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func directClient(t *testing.T, env map[string]string, rec *hostRecorder) (Client, error) {
	t.Helper()
	cfg := config.Config{LLM: config.LLM{Provider: "router", MaxTokens: 100}}
	return NewClient(cfg, BuildDeps{HTTP: &http.Client{Transport: rec}, Getenv: lookup(env), DirectOnly: true})
}

func TestDirectOnlyLeavesPrivateBackendsOut(t *testing.T) {
	rec := &hostRecorder{}
	c, err := directClient(t, map[string]string{
		"LLM_BACKEND_1_NAME": "small", "LLM_BACKEND_1_KIND": "private-llm", "LLM_BACKEND_1_REQUEST_QUEUE": "a.fifo",
		"LLM_BACKEND_2_NAME": "big", "LLM_BACKEND_2_KIND": "openai-compatible", "LLM_BACKEND_2_MODEL": "m", "LLM_BACKEND_2_KEY": "k", "LLM_BACKEND_2_BASE_URL": "http://heavy.test/v1",
		"LLM_ROUTE_HEAVY": "big", "LLM_ROUTE_LIGHT": "small",
	}, rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Chat(WithRoute(context.Background(), RouteLight), []wire.Message{{Role: "user", Content: wire.Content{Text: "hi"}}}, nil, "s"); err != nil {
		t.Fatal(err)
	}
	if len(rec.hosts) != 1 || rec.hosts[0] != "heavy.test" {
		t.Fatalf("calls went to %v", rec.hosts)
	}
}

func TestDirectOnlyWithOnlyPrivateBackendsSaysSo(t *testing.T) {
	_, err := directClient(t, map[string]string{
		"LLM_BACKEND_1_NAME": "small", "LLM_BACKEND_1_KIND": "private-llm", "LLM_BACKEND_1_REQUEST_QUEUE": "a.fifo",
		"LLM_BACKEND_2_NAME": "big", "LLM_BACKEND_2_KIND": "private-llm", "LLM_BACKEND_2_REQUEST_QUEUE": "b.fifo",
		"LLM_ROUTE_HEAVY": "big", "LLM_ROUTE_LIGHT": "small",
	}, &hostRecorder{})
	if !errors.Is(err, ErrNoDirectBackend) {
		t.Fatalf("err %v", err)
	}
	cfg := config.Config{LLM: config.LLM{Provider: "private-llm"}}
	if _, err := NewClient(cfg, BuildDeps{DirectOnly: true}); !errors.Is(err, ErrNoDirectBackend) {
		t.Fatalf("single private provider: %v", err)
	}
}
