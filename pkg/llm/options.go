package llm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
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

	// Agent-only (the worker leaves them zero). PromptCache sends the system prompt as one
	// cache_control block and marks the last tool; Effort (non-empty) sends output_config;
	// KeepReasoning keeps message.reasoning_content on the parsed text block; KeepThinking returns the Anthropic response content whole, thinking blocks included;
	// AnthropicRetries is the SDK's retry count (its default is 2; the worker's bare fetch is 0).
	PromptCache      bool
	Effort           string
	KeepThinking     bool
	KeepReasoning    bool // OpenAI path: parse reasoning_content into the text block (a reasoning-only reply keeps its block)
	AnthropicRetries int
}

// HTTPError is a non-2xx answer. Error() is `label status: body` (body cut to errBodyLimit), the
// text callers and the failure classifier have always seen; returned as *HTTPError (errors.As with a *HTTPError target); the fields let them branch on Status.
type HTTPError struct {
	Label  string
	Status int
	Body   string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%s %d: %s", e.Label, e.Status, e.Body) }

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

// userAgent is set on every request: a default library UA is blocked by Cloudflare (error 1010).
const userAgent = "nightjar"

// sleep waits d or until ctx ends; a variable so tests need not wait.
var sleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// PostJSON is postJSON with no retries, for formats whose TypeScript twin uses a bare fetch
// (agent-builder): one attempt, the same error texts, the same user agent.
func PostJSON(ctx context.Context, hc *http.Client, label, url string, headers map[string]string, body any) ([]byte, error) {
	return postJSON(ctx, hc, label, url, headers, body, 0)
}

// postJSON sends body as JSON and returns the 2xx response body. A non-2xx becomes an error that
// carries the backend's reason (`label status: body`), never the URL or a header; a transport
// error is `label: connection error` (the private host stays out of Slack, the detail is logged).
// retries is the openai SDK's behaviour: transport errors and 408, 409, 429, >=500 are retried
// up to that many times, backing off 0.5 s, 1 s... or per Retry-After, rebuilding the request
// each time.
func postJSON(ctx context.Context, hc *http.Client, label, url string, headers map[string]string, body any, retries int) ([]byte, error) {
	payload, err := response.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%s: encode request: %w", label, err)
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	for attempt := 0; ; attempt++ {
		data, status, hdr, err := doOnce(ctx, hc, label, url, headers, payload)
		retryable := (err != nil && ctx.Err() == nil && status == 0) || status == 408 || status == 409 || status == 429 || status >= 500
		if (err == nil && status < 300) || !retryable || attempt >= retries {
			if err == nil && status >= 300 {
				err = &HTTPError{Label: label, Status: status, Body: truncateRunes(string(data), errBodyLimit)}
			}
			return data, err
		}
		if serr := sleep(ctx, backoff(attempt, hdr)); serr != nil {
			return nil, fmt.Errorf("%s: %w", label, serr)
		}
	}
}

// doOnce makes one attempt. status is 0 when there was no response; a non-2xx is not an error here.
func doOnce(ctx context.Context, hc *http.Client, label, url string, headers map[string]string, payload []byte) ([]byte, int, http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, nil, fmt.Errorf("%s: invalid request", label)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := hc.Do(req)
	if err != nil {
		slog.Warn("llm transport error", "label", label, "error", err.Error())
		if ctx.Err() != nil {
			return nil, 0, nil, fmt.Errorf("%s: %w", label, ctx.Err())
		}
		return nil, 0, nil, fmt.Errorf("%s: connection error", label)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return nil, res.StatusCode, res.Header, fmt.Errorf("%s: read response: %w", label, err)
	}
	return data, res.StatusCode, res.Header, nil
}

// backoff is the SDK's schedule: Retry-After-ms / Retry-After (under 60 s) when sent, else
// min(0.5 s * 2^attempt, 8 s) less up to 25% jitter.
func backoff(attempt int, h http.Header) time.Duration {
	if ms, err := strconv.ParseFloat(h.Get("Retry-After-Ms"), 64); err == nil && ms >= 0 && ms < 60000 {
		return time.Duration(ms * float64(time.Millisecond))
	}
	if v := h.Get("Retry-After"); v != "" {
		if s, err := strconv.ParseFloat(v, 64); err == nil && s >= 0 && s < 60 {
			return time.Duration(s * float64(time.Second))
		}
		if t, err := http.ParseTime(v); err == nil {
			if d := time.Until(t); d >= 0 && d < 60*time.Second {
				return d
			}
		}
	}
	d := min(500*time.Millisecond<<attempt, 8*time.Second)
	return time.Duration(float64(d) * (1 - 0.25*rand.Float64()))
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
