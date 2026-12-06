package logger

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

func TestLoggerAddsCorrelationID(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	FromContext(WithCorrelationID(context.Background(), "c1")).Info("hi")
	if !strings.Contains(buf.String(), `"correlationId":"c1"`) {
		t.Errorf("got %s", buf.String())
	}
	buf.Reset()
	FromContext(context.Background()).Info("hi")
	if strings.Contains(buf.String(), "correlationId") {
		t.Errorf("unexpected id: %s", buf.String())
	}
}

func TestNewLevel(t *testing.T) {
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	if New("debug").Enabled(context.Background(), slog.LevelDebug) == false {
		t.Error("debug off")
	}
	if New("bogus").Enabled(context.Background(), slog.LevelDebug) {
		t.Error("bogus should be info")
	}
}

func TestLogLineCarriesTraceIDs(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	tid, _ := trace.TraceIDFromHex("0af7651916cd43dd8448eb211c80319c")
	sid, _ := trace.SpanIDFromHex("b7ad6b7169203331")
	ctx := trace.ContextWithSpanContext(context.Background(),
		trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled}))
	FromContext(ctx).Info("hi")
	for _, w := range []string{`"trace_id":"0af7651916cd43dd8448eb211c80319c"`, `"span_id":"b7ad6b7169203331"`, `"trace_flags":"01"`} {
		if !strings.Contains(buf.String(), w) {
			t.Errorf("missing %s in %s", w, buf.String())
		}
	}
	buf.Reset()
	FromContext(context.Background()).Info("hi")
	if strings.Contains(buf.String(), "trace_id") {
		t.Errorf("no span, no ids: %s", buf.String())
	}
}
