package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ValidationError is an expected refusal (a guardrail, bad input): logged without a stack.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// UpstreamError is an expected operational failure (an upstream is down): logged without a stack.
type UpstreamError struct {
	Msg     string
	Service string // kubernetes | prometheus | alertmanager | loki | tracing
	Cause   error
}

func (e *UpstreamError) Error() string { return e.Msg }
func (e *UpstreamError) Unwrap() error { return e.Cause }

// HTTPError is an upstream's non-2xx answer, shaped like the axios error conciseCause reads:
// Data is the decoded body (a string, or what JSON decoding gives), nil when the body was empty.
type HTTPError struct {
	Status int
	Msg    string
	Data   any
}

func (e *HTTPError) Error() string { return e.Msg }

// BodyError is a client error that carries the API's own Status body (K8s ApiException): Body is
// a JSON string or an already-decoded object.
type BodyError struct {
	Msg  string
	Body any
}

func (e *BodyError) Error() string { return e.Msg }

var (
	wsRun       = regexp.MustCompile(`\s+`)
	dumpTail    = regexp.MustCompile(`\n(?:Body|Headers):`)
	maxCauseLen = 500
)

// conciseCause is conciseCause in utils/errors/index.ts: the upstream's own explanation instead of
// a bare status code or a whole HTTP dump.
func conciseCause(err error) string {
	var he *HTTPError
	if errors.As(err, &he) && he.Data != nil {
		if detail := strings.TrimSpace(httpDetail(he.Data)); detail != "" {
			s := wsRun.ReplaceAllString(strings.TrimSpace(statusPrefix(he.Status)+detail), " ")
			if r := []rune(s); len(r) > maxCauseLen {
				s = string(r[:maxCauseLen])
			}
			return s
		}
	}
	var be *BodyError
	if errors.As(err, &be) {
		if msg := bodyMessage(be.Body); msg != "" {
			return msg
		}
	}
	msg := dumpTail.Split(err.Error(), 2)[0]
	return strings.TrimSpace(strings.ReplaceAll(msg, "\n", " "))
}

// ConciseCause is conciseCause for a tool that reports a failure as data (changes' `unread`).
func ConciseCause(err error) string { return conciseCause(err) }

func statusPrefix(status int) string {
	if status == 0 {
		return ""
	}
	return fmt.Sprintf("%d ", status)
}

// httpDetail is `typeof data === "string" ? data : data.error ?? data.message`; "" when not a string.
func httpDetail(data any) string {
	if s, ok := data.(string); ok {
		return s
	}
	m, _ := data.(map[string]any)
	v, has := m["error"]
	if !has || v == nil {
		v = m["message"]
	}
	s, _ := v.(string)
	return s
}

func bodyMessage(body any) string {
	if s, ok := body.(string); ok {
		var parsed any
		if json.Unmarshal([]byte(s), &parsed) != nil {
			return ""
		}
		body = parsed
	}
	m, _ := body.(map[string]any)
	s, _ := m["message"].(string)
	return s
}

// WithUpstream wraps err as "<label>: <err>" for service, except a ValidationError, which is
// already a complete user-facing sentence and passes through (withUpstream in errors/index.ts).
func WithUpstream(service, label string, err error) error {
	if err == nil {
		return nil
	}
	var ve *ValidationError
	if errors.As(err, &ve) {
		return err
	}
	return &UpstreamError{Msg: label + ": " + conciseCause(err), Service: service, Cause: err}
}

func isExpected(err error) bool {
	var ue *UpstreamError
	var ve *ValidationError
	return errors.As(err, &ue) || errors.As(err, &ve)
}
