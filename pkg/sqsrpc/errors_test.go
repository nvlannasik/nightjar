package sqsrpc

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Callers word their own texts from the typed error; the default text stays the MCP bridge's.
func TestTypedErrors(t *testing.T) {
	f := newFake(func(b map[string]any) any { return map[string]any{"requestId": b["requestId"], "error": "boom"} })
	d := NewDispatcher(f, "r.fifo", Options{PollWaitSeconds: 1, NewID: func() string { return "id-1" }})
	defer d.Shutdown()
	_, err := d.Request(context.Background(), "q", body, time.Second, "lab")
	var e *Error
	if !errors.Is(err, ErrRemote) || !errors.As(err, &e) || e.Msg != "boom" || e.RequestID != "id-1" {
		t.Fatalf("remote: %#v", err)
	}
	f.answer = func(b map[string]any) any { return map[string]any{"requestId": b["requestId"]} }
	_, err = d.Request(context.Background(), "q", body, time.Second, "lab")
	if !errors.Is(err, ErrEmptyEnvelope) || !errors.As(err, &e) || e.RequestID != "id-1" {
		t.Fatalf("empty: %#v", err)
	}
	f.answer = func(map[string]any) any { return nil }
	_, err = d.Request(context.Background(), "q", body, 30*time.Millisecond, "lab")
	if !errors.Is(err, ErrTimeout) || !errors.As(err, &e) || e.Timeout != 30*time.Millisecond || e.RequestID != "id-1" {
		t.Fatalf("timeout: %#v", err)
	}
	f.sendErr = errors.New("net down")
	_, err = d.Request(context.Background(), "q", body, time.Second, "lab")
	if !errors.Is(err, ErrSend) || !errors.As(err, &e) || e.Cause.Error() != "net down" || err.Error() != "bridge lab: send: net down" {
		t.Fatalf("send: %#v", err)
	}
	d.Shutdown()
	_, err = d.Request(context.Background(), "q", body, time.Second, "lab")
	if !errors.Is(err, ErrShutdown) {
		t.Fatalf("shutdown: %#v", err)
	}
}

// The MCP bridge (internal/agent/mcpsqs) shows these Error() texts as they were before the types existed.
func TestMCPBridgeTextsUnchanged(t *testing.T) {
	for want, e := range map[string]*Error{
		"bridge c: expired":                    {Kind: ErrRemote, Label: "c", Msg: "expired"},
		"bridge c returned an empty envelope":  {Kind: ErrEmptyEnvelope, Label: "c"},
		"bridge c did not answer within 0.05s": {Kind: ErrTimeout, Label: "c", Timeout: 50 * time.Millisecond},
		"bridge c did not answer within 45s":   {Kind: ErrTimeout, Label: "c", Timeout: 45 * time.Second},
		"bridge c: send: nope":                 {Kind: ErrSend, Label: "c", Cause: errors.New("nope")},
		"MCP SQS dispatcher shutting down":     {Kind: ErrShutdown, Msg: "MCP SQS dispatcher shutting down"},
		"sqs dispatcher shutting down":         {Kind: ErrShutdown, Msg: "sqs dispatcher shutting down"},
	} {
		if e.Error() != want {
			t.Errorf("got %q want %q", e.Error(), want)
		}
	}
}
