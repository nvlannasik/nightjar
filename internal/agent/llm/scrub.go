package llm

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/llm/backend"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

const redacted = "[redacted]"

// scrubbed wraps a backend so an error it returns never carries that backend's own secrets: Slack
// shows these texts and the TS agent did not strip them. errors.Is
// (context.Canceled) still works through its Is method, and errors.As(*wire.HTTPError) yields a scrubbed copy.
type scrubbed struct {
	backend.Backend
	clean func(string) string
}

// scrub returns b unchanged when there is nothing to hide. Empty values are never replaced, nor is
// the "none" key that OPENAI_COMPATIBLE_API_KEY defaults to (it is not a key, and "none" is a word).
func scrub(b backend.Backend, apiKey, baseURL, queue string) backend.Backend {
	var literals []string // longest first: the URL before its host before the key
	if baseURL != "" {
		literals = append(literals, baseURL, strings.TrimRight(baseURL, "/"))
		if u, err := url.Parse(baseURL); err == nil && u.Host != "" {
			literals = append(literals, u.Host)
		}
	}
	if apiKey != "" && apiKey != "none" {
		literals = append(literals, apiKey)
	}
	var queueRE *regexp.Regexp
	if queue != "" { // the queue's name, and any URL that contains it
		queueRE = regexp.MustCompile(`\S*` + regexp.QuoteMeta(queue) + `\S*`)
	}
	if len(literals) == 0 && queueRE == nil {
		return b
	}
	return scrubbed{b, func(s string) string {
		if queueRE != nil {
			s = queueRE.ReplaceAllString(s, redacted)
		}
		for _, l := range literals {
			if l != "" {
				s = strings.ReplaceAll(s, l, redacted)
			}
		}
		return s
	}}
}

// Unwrap is for tests and wiring checks that want the real client.
func (s scrubbed) Unwrap() backend.Backend { return s.Backend }

func (s scrubbed) Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (wire.Response, error) {
	res, err := s.Backend.Chat(ctx, msgs, tools, system)
	if err != nil {
		err = &scrubbedError{err: err, msg: s.clean(err.Error()), clean: s.clean}
	}
	return res, err
}

type scrubbedError struct {
	err   error
	msg   string
	clean func(string) string
}

func (e *scrubbedError) Error() string { return e.msg }

// Is answers errors.Is (context.Canceled, deadlines) from the inner error. There is deliberately no
// Unwrap: it would hand errors.As the raw inner error, whose own fields can hold the secret.
func (e *scrubbedError) Is(target error) bool { return errors.Is(e.err, target) }

// As hands out a scrubbed copy of an HTTPError; the original's Body holds the echoed secret.
func (e *scrubbedError) As(target any) bool {
	t, ok := target.(**wire.HTTPError)
	if !ok {
		return false
	}
	var he *wire.HTTPError
	if !errors.As(e.err, &he) {
		return false
	}
	*t = &wire.HTTPError{Label: e.clean(he.Label), Status: he.Status, Body: e.clean(he.Body)}
	return true
}
