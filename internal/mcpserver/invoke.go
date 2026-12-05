package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime/debug"
	"time"
	"uuid"

	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// Outcome is what a transport sends back for one tool call.
type Outcome struct {
	Text    string
	IsError bool
}

func fail(format string, a ...any) Outcome {
	return Outcome{Text: "Error: " + fmt.Sprintf(format, a...), IsError: true}
}

// Invoke is the one place a tool runs, for every transport: validation, the timeout, the log
// lines, redaction. Over SQS nothing validates before it, so this stands between a queue message
// and a handler. Transports pass timeout = UPSTREAM_TIMEOUT_SECONDS + 5 s (Config.HandlerTimeout).
func Invoke(ctx context.Context, t Tool, raw json.RawMessage, timeout time.Duration) Outcome {
	start := time.Now()
	if logger.CorrelationID(ctx) == "" { // invoke.ts: a fresh id when the transport passed none
		ctx = logger.WithCorrelationID(ctx, uuid.NewV4().String())
	}
	log := logger.FromContext(ctx)
	args, err := ValidateArgs(t.InputSchema, raw)
	if err != nil {
		log.Warn("Tool input rejected: "+t.Name, "toolName", t.Name, "error", err.Error())
		return fail("invalid arguments for %s: %s", t.Name, err)
	}
	input := truncate(mustJSON(args), 200)
	log.Debug("Tool called: "+t.Name, "toolName", t.Name, "input", input)

	result, err := runWithTimeout(ctx, t, args, timeout)
	if err == nil {
		var text []byte
		var hits int
		if text, hits, err = marshalRedacted(result); err == nil {
			attrs := []any{"toolName", t.Name, "status", "ok", "duration", time.Since(start).Milliseconds(),
				"resultSize", fmt.Sprintf("%.2fKB", float64(len(text))/1024)}
			if hits > 0 {
				attrs = append(attrs, "redacted", hits)
			}
			log.Info("Tool executed: "+t.Name, attrs...)
			return Outcome{Text: string(text)}
		}
	}
	msg := RedactString(err.Error())
	attrs := []any{"toolName", t.Name, "status", "error", "duration", time.Since(start).Milliseconds(),
		"input", input, "error", msg}
	// Expected failures log as one line; unexpected ones keep the stack, they are the bugs.
	if !isExpected(err) {
		attrs = append(attrs, "stack", string(debug.Stack()))
	}
	log.Error("Tool failed: "+t.Name, attrs...)
	return Outcome{Text: "Error: " + msg, IsError: true}
}

func marshalRedacted(result any) ([]byte, int, error) {
	b, err := response.Marshal(result)
	if err != nil {
		return nil, 0, err
	}
	return redactJSON(b)
}

type handlerResult struct {
	v   any
	err error
}

// runWithTimeout runs the handler under a context cancelled at the timeout, so a handler that
// honours its context stops; one that ignores it is abandoned (its buffered send never blocks).
func runWithTimeout(ctx context.Context, t Tool, args Args, timeout time.Duration) (any, error) {
	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan handlerResult, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- handlerResult{err: fmt.Errorf("panic: %v", p)}
			}
		}()
		v, err := t.Handle(hctx, args)
		done <- handlerResult{v, err}
	}()
	select {
	case r := <-done:
		return r.v, r.err
	case <-hctx.Done():
		if ctx.Err() != nil {
			return nil, fmt.Errorf("tool %s cancelled", t.Name)
		}
		return nil, fmt.Errorf("tool %s timed out after %dms", t.Name, timeout.Milliseconds())
	}
}

func mustJSON(v any) string {
	b, err := response.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
