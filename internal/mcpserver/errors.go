package mcpserver

import (
	"errors"
	"fmt"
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

// TS conciseCause (whitespace collapse + 500-char cap, 7 cases in src/utils/errors/index.test.ts) is
// ported by the first upstream-tool task.
//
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
	return &UpstreamError{Msg: fmt.Sprintf("%s: %s", label, err), Service: service, Cause: err}
}

func isExpected(err error) bool {
	var ue *UpstreamError
	var ve *ValidationError
	return errors.As(err, &ue) || errors.As(err, &ve)
}
