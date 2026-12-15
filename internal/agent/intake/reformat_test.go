package intake

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

type reformLLM struct {
	out      string
	err      error
	msgs     []wire.Message
	tools    []wire.ToolDefinition
	system   string
	route    string
	thread   string
	calls    int
	respUsed *wire.TokenUsage
}

func (f *reformLLM) Chat(ctx context.Context, m []wire.Message, tools []wire.ToolDefinition, system string) (llm.Response, error) {
	f.calls++
	f.msgs, f.tools, f.system = m, tools, system
	if rc := llm.RouteOf(ctx); rc != nil {
		f.route = rc.Route
	}
	f.thread = logger.CorrelationID(ctx)
	if f.err != nil {
		return llm.Response{}, f.err
	}
	return llm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: f.out}}, Usage: f.respUsed}, Backend: "b", Route: "light", Model: "m"}, nil
}

type usageRec struct{ rows []usage.Row }

func (u *usageRec) Record(_ context.Context, r usage.Row) { u.rows = append(u.rows, r) }

// testdata/reformat_golden.json is what TS reformatToConversation sent (messages, tools, system) and
// returned for five inputs; the model's text is in llmOut.
func TestReformatEqualsTS(t *testing.T) {
	raw, err := os.ReadFile("testdata/reformat_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		In, LlmOut, Out string
		Messages        []map[string]any
		Tools           []any
		System          string
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 5 {
		t.Fatalf("golden has %d cases, want 5", len(cases))
	}
	for i, c := range cases {
		f := &reformLLM{out: c.LlmOut}
		u := &usageRec{}
		rf := NewReformatter(f, nil, u)
		got, err := rf.Reformat(logger.WithCorrelationID(context.Background(), "9.9"), c.In)
		if err != nil || got != c.Out {
			t.Errorf("case %d: got %q (%v), want %q", i, got, err, c.Out)
		}
		var gotMsgs []map[string]any
		b, _ := json.Marshal(f.msgs)
		_ = json.Unmarshal(b, &gotMsgs)
		if !reflect.DeepEqual(gotMsgs, c.Messages) || f.system != c.System || len(f.tools) != 0 {
			t.Errorf("case %d: request differs from TS (system %q, %d tools)", i, f.system, len(f.tools))
		}
		if f.route != llm.RouteLight {
			t.Errorf("case %d: route %q, want light", i, f.route)
		}
	}
}

func TestReformatRecordsUsageWithNoThread(t *testing.T) {
	f := &reformLLM{out: "ok", respUsed: &wire.TokenUsage{InputTokens: 3, OutputTokens: 4}}
	u := &usageRec{}
	if _, err := NewReformatter(f, nil, u).Reformat(logger.WithCorrelationID(context.Background(), "1.1"), "x"); err != nil {
		t.Fatal(err)
	}
	if len(u.rows) != 1 || u.rows[0].ThreadTs != "" || u.rows[0].Usage.InputTokens != 3 || u.rows[0].Route != "light" {
		t.Errorf("rows = %+v: one row, never a thread", u.rows)
	}
}

// I6: 3f wires a typed-nil *usage.Store when the DB is off; recording through it is off, never a panic.
func TestReformatWithATypedNilUsageStore(t *testing.T) {
	var none *usage.Store
	f := &reformLLM{out: "ok", respUsed: &wire.TokenUsage{InputTokens: 3}}
	if out, err := NewReformatter(f, nil, none).Reformat(context.Background(), "x"); err != nil || out != "ok" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestReformatErrorIsReturnedAndWrappedOnce(t *testing.T) {
	f := &reformLLM{err: context.DeadlineExceeded}
	rf := NewReformatter(f, nil, nil)
	if out, err := rf.Reformat(context.Background(), "x"); err == nil || out != "" {
		t.Errorf("out %q err %v: the caller keeps its own text on error", out, err)
	}
	// NewReformatter on an instrumented client does not wrap twice.
	if again := NewReformatter(rf.LLM, nil, nil); again.LLM != rf.LLM {
		t.Error("an already instrumented client was wrapped again")
	}
}

// TS: a conversation-mode follow-up that leaks RCA structure is reformatted, THEN card-promise scrubbed.
func TestARealReformatterPlugsIntoTheFollowUp(t *testing.T) {
	f := &reformLLM{out: "Short: same cause. A card will be posted shortly."}
	rca := answerOf(t, "alert-error-rate-proposal")
	w, _ := followed(t, rca, func(d *WorkerDeps) { d.Reformat = NewReformatter(f, nil, nil).Reformat })
	got := w.texts()
	if f.calls != 1 || f.route != llm.RouteLight || !strings.Contains(f.msgs[0].Content.Text, "---\n\n"+rca) {
		t.Errorf("calls %d route %q: the leaked RCA is sent once, light", f.calls, f.route)
	}
	if len(got) < 2 || !strings.Contains(got[1], "Short: same cause.") || strings.Contains(got[1], "shortly") {
		t.Fatalf("posts = %q", got)
	}
}
