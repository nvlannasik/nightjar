package tracing

import (
	"context"
	"encoding/json"
	"math"
	"net/url"
	"strconv"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// jaeger is the Jaeger Query API; it speaks microseconds.
type jaeger struct{ http *mcpserver.HTTPClient }

type jaegerSpan struct {
	SpanID        json.RawMessage `json:"spanID"`
	OperationName json.RawMessage `json:"operationName"`
	ProcessID     string          `json:"processID"`
	Duration      json.RawMessage `json:"duration"`
	StartTime     json.RawMessage `json:"startTime"`
	References    []struct {
		RefType string `json:"refType"`
		SpanID  string `json:"spanID"`
	} `json:"references"`
	Tags json.RawMessage `json:"tags"`
}

type jaegerTrace struct {
	TraceID   json.RawMessage `json:"traceID"`
	Processes map[string]struct{ ServiceName *string }
	Spans     []jaegerSpan
}

func (t jaegerTrace) serviceOf(processID string) *string { return t.Processes[processID].ServiceName }

func (s jaegerSpan) childOf() string {
	for _, r := range s.References {
		if r.RefType == "CHILD_OF" {
			return r.SpanID
		}
	}
	return ""
}

func (s jaegerSpan) hasChildOf() bool {
	for _, r := range s.References {
		if r.RefType == "CHILD_OF" {
			return true
		}
	}
	return false
}

func (j jaeger) fetch(ctx context.Context, path string, p url.Values) ([]jaegerTrace, error) {
	body, err := j.http.Get(ctx, path, p)
	if err != nil {
		return nil, err
	}
	var res struct{ Data []jaegerTrace }
	err = json.Unmarshal(body, &res)
	return res.Data, err
}

func (j jaeger) searchTraces(ctx context.Context, p searchParams) ([]traceSummary, error) {
	if p.service == "" {
		return nil, &mcpserver.ValidationError{Msg: "Jaeger trace search requires a 'service' name"}
	}
	params := url.Values{"service": {p.service}, "start": {strconv.FormatInt(p.startSec*1e6, 10)},
		"end": {strconv.FormatInt(p.endSec*1e6, 10)}, "limit": {strconv.Itoa(p.limit)}}
	if p.minDurationMs != 0 {
		params.Set("minDuration", strconv.Itoa(p.minDurationMs)+"ms")
	}
	traces, err := j.fetch(ctx, "/api/traces", params)
	if err != nil {
		return nil, err
	}
	out := make([]traceSummary, 0, len(traces))
	for i := range traces {
		out = append(out, traces[i].summary())
	}
	return out, nil
}

// summary is the search row: the root span is the first without a CHILD_OF reference, else the first.
func (t jaegerTrace) summary() traceSummary {
	s := traceSummary{TraceID: t.TraceID, DurationMs: json.RawMessage("0")}
	if len(t.Spans) == 0 {
		return s
	}
	root := t.Spans[0]
	for _, sp := range t.Spans {
		if !sp.hasChildOf() {
			root = sp
			break
		}
	}
	if svc := t.serviceOf(root.ProcessID); svc != nil {
		s.RootService = *svc
	}
	_ = json.Unmarshal(root.OperationName, &s.RootName)
	if len(root.Duration) > 0 && string(root.Duration) != "null" {
		s.DurationMs = numRaw(mcpserver.JSNumber(root.Duration) / 1e3)
	}
	s.StartTime = mcpserver.ISOFromMillis(microToMs(root.StartTime))
	return s
}

func (j jaeger) getTrace(ctx context.Context, traceID string) (normalizedTrace, error) {
	traces, err := j.fetch(ctx, "/api/traces/"+traceID, nil)
	if err != nil {
		return normalizedTrace{}, err
	}
	if len(traces) == 0 {
		return summarize(traceID, nil), nil
	}
	t := traces[0]
	spans := make([]normalizedSpan, 0, len(t.Spans))
	for _, s := range t.Spans {
		svc := "unknown"
		if p := t.serviceOf(s.ProcessID); p != nil {
			svc = *p
		}
		dur := mcpserver.JSNumber(s.Duration) / 1e3
		spans = append(spans, normalizedSpan{
			SpanID: s.SpanID, ParentSpanID: s.childOf(), Service: svc, Name: s.OperationName,
			DurationMs: numRaw(dur), StartTime: mcpserver.ISOFromMillis(microToMs(s.StartTime)),
			Error: jaegerError(s.Tags), startMs: microToMs(s.StartTime), dur: dur,
		})
	}
	return summarize(traceID, spans), nil
}

func (j jaeger) listServices(ctx context.Context) (json.RawMessage, error) {
	body, err := j.http.Get(ctx, "/api/services", nil)
	if err != nil {
		return nil, err
	}
	var res struct{ Data json.RawMessage }
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, err
	}
	return orEmptyArray(res.Data), nil
}

// jaegerError: an error tag, an otel ERROR status, or an HTTP 5xx.
func jaegerError(tags json.RawMessage) bool {
	var list []struct {
		Key   string
		Value json.RawMessage
	}
	_ = json.Unmarshal(tags, &list)
	for _, t := range list {
		v := string(t.Value)
		switch {
		case t.Key == "error" && (v == "true" || v == `"true"`):
			return true
		case t.Key == "otel.status_code" && v == `"ERROR"`:
			return true
		case t.Key == "http.status_code" && mcpserver.JSNumber(t.Value) >= 500 && !math.IsNaN(mcpserver.JSNumber(t.Value)):
			return true
		}
	}
	return false
}
