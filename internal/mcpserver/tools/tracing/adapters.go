package tracing

import (
	"context"
	"encoding/json"
	"math"
	"strings"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// Backend-agnostic shapes. Tempo (OTLP) and Jaeger return wildly different JSON; both are
// normalized to this compact form so one playbook works for either. Field order is the TS
// object literals' order.

type traceSummary struct {
	TraceID     json.RawMessage `json:"traceId,omitempty"`
	RootService string          `json:"rootService"`
	RootName    string          `json:"rootName"`
	DurationMs  json.RawMessage `json:"durationMs"`
	StartTime   string          `json:"startTime"`
}

type normalizedSpan struct {
	SpanID       json.RawMessage `json:"spanId,omitempty"`
	ParentSpanID string          `json:"parentSpanId,omitempty"`
	Service      string          `json:"service"`
	Name         json.RawMessage `json:"name,omitempty"`
	DurationMs   json.RawMessage `json:"durationMs"`
	StartTime    string          `json:"startTime"`
	Error        bool            `json:"error"`
	startMs, dur float64         // for summarize; NaN when unknown
}

type normalizedTrace struct {
	TraceID    string           `json:"traceId"`
	DurationMs json.RawMessage  `json:"durationMs"`
	SpanCount  int              `json:"spanCount"`
	Spans      []normalizedSpan `json:"spans"`
}

type searchParams struct {
	service       string
	minDurationMs int
	startSec      int64
	endSec        int64
	limit         int
}

type adapter interface {
	searchTraces(ctx context.Context, p searchParams) ([]traceSummary, error)
	getTrace(ctx context.Context, traceID string) (normalizedTrace, error)
	listServices(ctx context.Context) (json.RawMessage, error)
}

// numRaw is a JS number as JSON.stringify prints it (NaN is null).
func numRaw(f float64) json.RawMessage {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return json.RawMessage("null")
	}
	b, _ := response.Marshal(f)
	return b
}

// truthy is JS truthiness for a JSON scalar.
func truthy(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	switch s {
	case "", "null", "false", `""`:
		return false
	}
	if s[0] == '"' {
		return true
	}
	f := mcpserver.JSNumber(raw)
	return math.IsNaN(f) || f != 0
}

func orEmptyArray(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage("[]")
	}
	return raw
}

// A span missing/holding a junk timestamp is "" — the rest of the trace is still worth showing.
func nanoToMs(raw json.RawMessage) float64  { return math.Trunc(mcpserver.JSNumber(raw) / 1e6) }
func microToMs(raw json.RawMessage) float64 { return math.Trunc(mcpserver.JSNumber(raw) / 1e3) }

// summarize: trace duration is the wall-clock span of the trace. Spans whose timestamp did not
// parse are dropped from the bounds (a single NaN would poison Math.max/min) but stay in spans.
func summarize(traceID string, spans []normalizedSpan) normalizedTrace {
	if spans == nil {
		spans = []normalizedSpan{}
	}
	lo, hi, haveStart, haveEnd := math.Inf(1), math.Inf(-1), false, false
	for _, s := range spans {
		if !math.IsNaN(s.startMs) {
			haveStart, lo = true, math.Min(lo, s.startMs)
		}
		if end := s.startMs + s.dur; !math.IsNaN(end) && !math.IsInf(end, 0) {
			haveEnd, hi = true, math.Max(hi, end)
		}
	}
	d := 0.0
	if haveStart && haveEnd {
		d = hi - lo
	}
	return normalizedTrace{TraceID: traceID, DurationMs: numRaw(d), SpanCount: len(spans), Spans: spans}
}
