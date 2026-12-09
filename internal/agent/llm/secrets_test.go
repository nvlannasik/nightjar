package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/llm/backend"
)

// TestFailureTextCarriesNoSecrets drives real OpenAI-compatible backends through the router and
// reads what a person would: the Slack text and the error message hold neither the API key nor
// the base URL (a refused connection, and a 401 from a live server).
func TestFailureTextCarriesNoSecrets(t *testing.T) {
	const key = "sk-very-secret-key-123"
	rejecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	}))
	defer rejecting.Close()
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close() // nothing listens any more: a transport error

	bs := map[string]backend.Backend{
		"refused": backend.NewOpenAI(backend.OpenAIOptions{BaseURL: deadURL, APIKey: key, Model: "m", MaxTokens: 10}),
		"auth":    backend.NewOpenAI(backend.OpenAIOptions{BaseURL: rejecting.URL, APIKey: key, Model: "m", MaxTokens: 10}),
	}
	r := router(t, bs, []string{"refused", "auth"}, nil, nil, NewHealth(0, 0, time.Now), "")
	_, err := r.Chat(context.Background(), nil, nil, "sys")
	if err == nil {
		t.Fatal("expected failure")
	}
	hosts := []string{key, deadURL, rejecting.URL, strings.TrimPrefix(deadURL, "http://"), strings.TrimPrefix(rejecting.URL, "http://")}
	for _, got := range []string{err.Error(), UserFacingError(err, WorkAlert)} {
		for _, secret := range hosts {
			if strings.Contains(got, secret) {
				t.Errorf("%q leaks %q", got, secret)
			}
		}
	}
	if !strings.Contains(err.Error(), "refused: OpenAI API: connection error") || !strings.Contains(err.Error(), "auth: OpenAI API 401: Unauthorized") {
		t.Errorf("unexpected text: %v", err)
	}
}
