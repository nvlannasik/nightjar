package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func probe(h func(context.Context, Args) (any, error)) Tool {
	return Tool{Name: "t_probe", InputSchema: json.RawMessage(probeSchema), Handle: h}
}

func run(t Tool, in string) Outcome {
	return Invoke(context.Background(), t, json.RawMessage(in), time.Second)
}

func TestInvokeReturnsMarshalledResult(t *testing.T) {
	var seen Args
	type res struct {
		Pods int    `json:"pods"`
		Q    string `json:"q"`
	}
	out := run(probe(func(_ context.Context, a Args) (any, error) { seen = a; return res{2, "a<b && c"}, nil }), `{"namespace":"sample-apps"}`)
	if out != (Outcome{Text: `{"pods":2,"q":"a<b && c"}`}) || seen.Str("namespace") != "sample-apps" {
		t.Errorf("%+v %v", out, seen)
	}
}

func TestInvokeAbsorbsStringForArray(t *testing.T) {
	var seen Args
	run(probe(func(_ context.Context, a Args) (any, error) { seen = a; return 1, nil }), `{"namespace":"x","filter":""}`)
	if got, ok := seen["filter"].([]any); !ok || len(got) != 0 {
		t.Errorf("filter = %#v", seen["filter"])
	}
}

func TestInvokeInvalidArgsNeverReachHandler(t *testing.T) {
	called := false
	out := run(probe(func(context.Context, Args) (any, error) { called = true; return 1, nil }), `{"filter":["a"]}`)
	if called || !out.IsError || !strings.HasPrefix(out.Text, "Error: invalid arguments for t_probe: namespace") {
		t.Errorf("called=%v %+v", called, out)
	}
}

func TestInvokeErrorText(t *testing.T) {
	out := run(probe(func(context.Context, Args) (any, error) { return nil, errors.New("boom") }), `{"namespace":"x"}`)
	if out != (Outcome{Text: "Error: boom", IsError: true}) {
		t.Errorf("%+v", out)
	}
}

func TestInvokeRedactsResultAndError(t *testing.T) {
	out := run(probe(func(context.Context, Args) (any, error) {
		return struct {
			Args []string `json:"args"`
			Pw   string   `json:"note"`
		}{[]string{"tunnel", "run", "--token", blob}, "password=hunter2xyz"}, nil
	}), `{"namespace":"default"}`)
	if out.Text != `{"args":["tunnel","run","--token","[REDACTED]"],"note":"password=[REDACTED]"}` {
		t.Errorf("result: %s", out.Text)
	}
	out = run(probe(func(context.Context, Args) (any, error) {
		return nil, &UpstreamError{Msg: "GET failed: Authorization: Bearer abcDEF123456ghiJKL789", Service: "loki"}
	}), `{"namespace":"x"}`)
	if out != (Outcome{Text: "Error: GET failed: Authorization: Bearer [REDACTED]", IsError: true}) {
		t.Errorf("error: %+v", out)
	}
}

func TestInvokeTimeout(t *testing.T) {
	cancelled := make(chan struct{})
	start := time.Now()
	out := Invoke(context.Background(), probe(func(ctx context.Context, _ Args) (any, error) {
		<-ctx.Done()
		close(cancelled)
		return nil, ctx.Err()
	}), json.RawMessage(`{"namespace":"x"}`), 50*time.Millisecond)
	if !out.IsError || !strings.Contains(out.Text, "timed out") || time.Since(start) > 200*time.Millisecond {
		t.Errorf("%+v after %v", out, time.Since(start))
	}
	if out.Text != "Error: tool t_probe timed out after 50ms" {
		t.Errorf("text %q", out.Text)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Error("handler context was not cancelled at the timeout")
	}
}

func TestInvokeLogsStackOnlyForUnexpectedErrors(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	for name, err := range map[string]error{"expected": &ValidationError{Msg: "no"}, "unexpected": errors.New("bug")} {
		buf.Reset()
		run(probe(func(context.Context, Args) (any, error) { return nil, err }), `{"namespace":"x"}`)
		if got := strings.Contains(buf.String(), `"stack"`); got != (name == "unexpected") {
			t.Errorf("%s: stack logged = %v: %s", name, got, buf.String())
		}
	}
}

func TestInvokeRecoversHandlerPanic(t *testing.T) {
	out := run(probe(func(context.Context, Args) (any, error) { panic("kaboom") }), `{"namespace":"x"}`)
	if !out.IsError || out.Text != "Error: panic: kaboom" {
		t.Errorf("%+v", out)
	}
}

func TestWithUpstream(t *testing.T) {
	ve := &ValidationError{Msg: "namespace not allowed"}
	if WithUpstream("kubernetes", "Failed to scale", ve) != error(ve) {
		t.Error("a ValidationError passes through")
	}
	err := WithUpstream("loki", "loki_query", errors.New("connect refused"))
	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.Service != "loki" || err.Error() != "loki_query: connect refused" {
		t.Errorf("%v", err)
	}
}

func TestInvokeAttachesCorrelationIDWhenMissing(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(old)
	tool := probe(func(context.Context, Args) (any, error) { return 1, nil })
	ids := map[string]bool{}
	for range 2 {
		buf.Reset()
		run(tool, `{"namespace":"x"}`)
		var line map[string]any
		id, _ := line["correlationId"].(string)
		if json.Unmarshal(buf.Bytes(), &line) != nil {
			t.Fatalf("bad log: %s", buf.String())
		}
		id, _ = line["correlationId"].(string)
		if id == "" {
			t.Fatalf("no correlationId: %s", buf.String())
		}
		ids[id] = true
	}
	if len(ids) != 2 {
		t.Errorf("ids not distinct: %v", ids)
	}
}
