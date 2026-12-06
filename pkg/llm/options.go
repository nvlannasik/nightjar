package llm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/nvlannasik/nightjar/pkg/response"
)

// Options are the per-call knobs of the worker's config (LLM_MODEL, LLM_MAX_TOKENS,
// LLM_TEMPERATURE, LLM_TOP_P, LLM_SEED, LLM_REASONING_EFFORT, LLM_USE_MAX_COMPLETION_TOKENS).
// Nil / empty means "not sent". A pointer to 0 is sent: temperature 0 is a real value.
type Options struct {
	Model                  string
	MaxTokens              int
	Temperature, TopP      *float64
	Seed                   *int
	ReasoningEffort        string
	UseMaxCompletionTokens bool
}

// requestTimeout matches the OpenAI SDK's own default so both formats behave the same; the SQS
// visibility extender covers long calls, this only stops a hung socket holding a slot for ever.
const requestTimeout = 600 * time.Second

// errBodyLimit caps the backend's reason carried in an error, so a Slack message stays small.
const errBodyLimit = 500

// IsEmptyTokenExhaustion reports a reasoning model that spent the whole output budget on hidden
// thinking and returned nothing — the one failure the caller retries (with double the budget).
// A partial answer is never retried.
func IsEmptyTokenExhaustion(r Response) bool {
	return r.StopReason == "max_tokens" && len(r.Content) == 0
}

// postJSON sends body as JSON and returns the 2xx response body. A non-2xx becomes an error that
// carries the backend's reason (`label status: body`), never the URL or a header.
func postJSON(ctx context.Context, hc *http.Client, label, url string, headers map[string]string, body any) ([]byte, error) {
	payload, err := response.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%s: encode request: %w", label, err)
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	res, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("%s: read response: %w", label, err)
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, fmt.Errorf("%s %d: %s", label, res.StatusCode, truncateRunes(string(data), errBodyLimit))
	}
	return data, nil
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
