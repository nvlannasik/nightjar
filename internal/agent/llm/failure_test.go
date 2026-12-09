package llm

import (
	"errors"
	"regexp"
	"strings"
	"testing"
)

const (
	deepseek = "402 Insufficient Balance (request_id: 583eef7f-7d39-4a33-a477-4f58f7e4dfb9)"
	chatgpt  = "429 You have no credits remaining. Add credits to continue using the API at https://platform.openai.com/settings/organization/billing/."
)

func TestClassifyFailure(t *testing.T) {
	for in, want := range map[string]FailureKind{
		deepseek: KindCredit, chatgpt: KindCredit, "429 Too Many Requests": KindRateLimit,
		"401 Incorrect API key provided": KindAuth, "Request timed out after 120000ms": KindTimeout,
		"LLM worker error: Agent builder 502: <html>": KindUnavailable, "something odd": KindOther,
	} {
		if got := ClassifyFailure(in); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}

// TestClassifiesGoErrorTexts: each text the Go backends produce lands in the kind TS gives the
// SDK/fetch text for the same event (computed with TS classifyFailure and isTerminalFailure).
func TestClassifiesGoErrorTexts(t *testing.T) {
	for _, c := range []struct {
		text     string
		kind     FailureKind
		terminal bool
	}{
		{"OpenAI API 402: Insufficient Balance", KindCredit, true},
		{"OpenAI API 401: bad key", KindAuth, true},
		{"Anthropic API 403: forbidden", KindAuth, true},
		{"OpenAI API 429: slow down", KindRateLimit, false},
		{"context deadline exceeded", KindTimeout, false},
		{"OpenAI API: context deadline exceeded", KindTimeout, false},
		{"OpenAI API: connection error", KindOther, false}, // TS: the SDK's "Connection error." is other
		{"SQS LLM timeout after 240000ms for requestId=abc", KindTimeout, false},
		{"LLM worker error: boom", KindOther, false},
		{"LLM worker returned an empty envelope for requestId=abc", KindOther, false},
		{"OpenAI API 503: down", KindUnavailable, false},
		{"Anthropic API 529: overloaded", KindUnavailable, false},
	} {
		if got := ClassifyFailure(c.text); got != c.kind {
			t.Errorf("%q: %s, want %s", c.text, got, c.kind)
		}
		if got := IsTerminalFailure(c.text); got != c.terminal {
			t.Errorf("%q terminal: %v, want %v", c.text, got, c.terminal)
		}
	}
}

func TestTerminalIsByWording(t *testing.T) {
	for _, r := range []string{"LLM worker error: 429 You have no credits remaining. Add credits to continue", "401 Unauthorized", "insufficient_quota", "invalid api key"} {
		if !IsTerminalFailure(r) {
			t.Errorf("%q should be terminal", r)
		}
	}
	for _, r := range []string{"SQS LLM timeout after 240000ms", "empty response (stop=end_turn)", "500 Internal Server Error"} {
		if IsTerminalFailure(r) {
			t.Errorf("%q should not be terminal", r)
		}
	}
}

func TestOneLine(t *testing.T) {
	stacked := errors.New(deepseek + "\n    at APIError.generate (file:///app/error.mjs:64:16)")
	if got := OneLine(stacked, 180); got != deepseek {
		t.Errorf("got %q", got)
	}
	if got := OneLine(errors.New("    at x (y:1:1)\nreal   line"), 180); got != "real line" {
		t.Errorf("got %q", got)
	}
	if got := OneLine(errors.New(strings.Repeat("x", 500)), 180); len([]rune(got)) != 180 || !strings.HasSuffix(got, "…") {
		t.Errorf("not cut to 180 runes with an ellipsis: %d", len([]rune(got)))
	}
	if OneLine(nil, 180) != "" {
		t.Error("nil error")
	}
}

func TestUserFacingBothOutOfCredit(t *testing.T) {
	err := &AllBackendsFailedError{Route: "heavy", Failures: []BackendFailure{
		{"deepseek", KindCredit, OneLine(errors.New(deepseek+"\n    at x"), 180)},
		{"chatgpt", KindCredit, OneLine(errors.New(chatgpt), 180)},
	}}
	if regexp.MustCompile(`\n\s+at\s`).MatchString(err.Error()) {
		t.Error("the error's own message carries a stack")
	}
	got := UserFacingError(err, WorkAlert)
	for _, want := range []string{
		"⚠️ *I could not investigate this alert* — every LLM backend I could use failed:\n",
		"• `deepseek` is out of credit — 402 Insufficient Balance",
		"• `chatgpt` is out of credit — 429 You have no credits remaining",
		"Nothing about the alert was checked, so it still needs a look by a person.",
		"Top up one of these backends, then mention me here",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}

func TestUserFacingOtherShapes(t *testing.T) {
	rl := &AllBackendsFailedError{Route: "heavy", Failures: []BackendFailure{{"chatgpt", KindRateLimit, "429 Too Many Requests"}}}
	m := UserFacingError(rl, WorkMention)
	if !strings.Contains(m, "usually passes within minutes") || strings.Contains(m, "still needs a look") {
		t.Errorf("rate limit: %s", m)
	}
	mixed := &AllBackendsFailedError{Failures: []BackendFailure{{"a", KindCredit, "x"}, {"b", KindTimeout, "y"}}}
	if !strings.Contains(UserFacingError(mixed, WorkLearn), "Fix the backend account or key") {
		t.Error("mixed credit + timeout")
	}
	timeouts := &AllBackendsFailedError{Failures: []BackendFailure{{"a", KindTimeout, "y"}}}
	if !strings.Contains(UserFacingError(timeouts, WorkRemediation), "if it keeps failing, the agent log has the details") {
		t.Error("default next step")
	}
	internal := UserFacingError(errors.New("MCP error -32001: Request timed out\n    at x"), WorkAlert)
	if !strings.Contains(internal, "an internal error: `MCP error -32001: Request timed out`.") || !strings.HasSuffix(internal, "Details are in the agent log.") {
		t.Errorf("internal: %s", internal)
	}
	if got := UserFacingError(&AllBackendsFailedError{}, WorkPostmortem); !strings.Contains(got, "I could not draft the postmortem* — no LLM backend was usable.") {
		t.Errorf("empty: %s", got)
	}
}

func TestTerminalIgnoresDigitsInsideIDs(t *testing.T) {
	if IsTerminalFailure("SQS LLM timeout after 240000ms for requestId=5c401d7e-0403-4a33-a477-4f58f7e4dfb9") {
		t.Error("a requestId containing 401/403 made a timeout terminal")
	}
	for _, in := range []string{"OpenAI API 401: bad key", "Anthropic API 403: forbidden"} {
		if !IsTerminalFailure(in) {
			t.Errorf("%q must stay terminal", in)
		}
	}
}
