package tracing

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// tempo is Grafana Tempo: TraceQL search + OTLP trace.
type tempo struct{ http *mcpserver.HTTPClient }

func (t tempo) searchTraces(ctx context.Context, p searchParams) ([]traceSummary, error) {
	var filters []string
	if p.service != "" {
		filters = append(filters, fmt.Sprintf(`resource.service.name="%s"`, p.service))
	}
	if p.minDurationMs != 0 {
		filters = append(filters, fmt.Sprintf("duration>%dms", p.minDurationMs))
	}
	q := "{" + strings.Join(filters, " && ") + "}" // "{}" = all spans
	body, err := t.http.Get(ctx, "/api/search", url.Values{
		"q": {q}, "start": {strconv.FormatInt(p.startSec, 10)}, "end": {strconv.FormatInt(p.endSec, 10)}, "limit": {strconv.Itoa(p.limit)}})
	if err != nil {
		return nil, err
	}
	var res struct {
		Traces []struct {
			TraceID           json.RawMessage `json:"traceID"`
			RootServiceName   string
			RootTraceName     string
			DurationMs        json.RawMessage
			StartTimeUnixNano json.RawMessage
		}
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, err
	}
	out := make([]traceSummary, 0, len(res.Traces))
	for _, tr := range res.Traces {
		s := traceSummary{TraceID: tr.TraceID, RootService: tr.RootServiceName, RootName: tr.RootTraceName, DurationMs: json.RawMessage("0")}
		if len(tr.DurationMs) > 0 && string(tr.DurationMs) != "null" {
			s.DurationMs = tr.DurationMs
		}
		if truthy(tr.StartTimeUnixNano) {
			s.StartTime = mcpserver.ISOFromMillis(nanoToMs(tr.StartTimeUnixNano))
		}
		out = append(out, s)
	}
	return out, nil
}

func (t tempo) getTrace(ctx context.Context, traceID string) (normalizedTrace, error) {
	body, err := t.http.Get(ctx, "/api/traces/"+traceID, nil)
	if err != nil {
		return normalizedTrace{}, err
	}
	return normalizeOtlp(traceID, body)
}

func (t tempo) listServices(ctx context.Context) (json.RawMessage, error) {
	body, err := t.http.Get(ctx, "/api/search/tag/service.name/values", nil)
	if err != nil {
		return nil, err
	}
	var res struct{ TagValues json.RawMessage }
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, err
	}
	return orEmptyArray(res.TagValues), nil
}

type otlpSpan struct {
	SpanID            json.RawMessage `json:"spanId"`
	ParentSpanID      string          `json:"parentSpanId"`
	Name              json.RawMessage `json:"name"`
	StartTimeUnixNano json.RawMessage `json:"startTimeUnixNano"`
	EndTimeUnixNano   json.RawMessage `json:"endTimeUnixNano"`
	Status            struct{ Code json.RawMessage }
}

type otlpBatch struct {
	Resource struct {
		Attributes []struct {
			Key   string
			Value struct {
				StringValue *string
				IntValue    json.RawMessage
			}
		}
	}
	ScopeSpans                  *[]struct{ Spans []otlpSpan }
	InstrumentationLibrarySpans *[]struct{ Spans []otlpSpan }
}

// service is attr(attributes, "service.name") ?? "unknown": stringValue, else String(intValue).
func (b otlpBatch) service() string {
	for _, a := range b.Resource.Attributes {
		if a.Key != "service.name" {
			continue
		}
		if a.Value.StringValue != nil {
			return *a.Value.StringValue
		}
		if raw := strings.Trim(string(a.Value.IntValue), `"`); len(a.Value.IntValue) > 0 && raw != "null" {
			return raw
		}
		break
	}
	return "unknown"
}

// normalizeOtlp reads OTLP/JSON: ids are hex strings, *UnixNano are stringified int64.
func normalizeOtlp(traceID string, data []byte) (normalizedTrace, error) {
	var d struct {
		Batches       *[]otlpBatch `json:"batches"`
		ResourceSpans *[]otlpBatch `json:"resourceSpans"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return normalizedTrace{}, err
	}
	batches := d.Batches
	if batches == nil {
		batches = d.ResourceSpans
	}
	var spans []normalizedSpan
	if batches != nil {
		for _, b := range *batches {
			scopes := b.ScopeSpans
			if scopes == nil {
				scopes = b.InstrumentationLibrarySpans
			}
			if scopes == nil {
				continue
			}
			svc := b.service()
			for _, sc := range *scopes {
				for _, s := range sc.Spans {
					spans = append(spans, otlpToSpan(svc, s))
				}
			}
		}
	}
	return summarize(traceID, spans), nil
}

func otlpToSpan(svc string, s otlpSpan) normalizedSpan {
	start := mcpserver.JSNumber(s.StartTimeUnixNano)
	dur := (mcpserver.JSNumber(s.EndTimeUnixNano) - start) / 1e6
	if math.IsNaN(dur) || math.IsInf(dur, 0) {
		dur = 0 // NaN serializes to null and breaks the summary
	}
	code := strings.TrimSpace(string(s.Status.Code))
	return normalizedSpan{
		SpanID: s.SpanID, ParentSpanID: s.ParentSpanID, Service: svc, Name: s.Name,
		DurationMs: numRaw(dur), StartTime: mcpserver.ISOFromMillis(nanoToMs(s.StartTimeUnixNano)),
		Error:   code == "2" || code == `"STATUS_CODE_ERROR"`,
		startMs: nanoToMs(s.StartTimeUnixNano), dur: dur,
	}
}
