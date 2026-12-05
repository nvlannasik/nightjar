package transport

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsmcp"
	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

var now = time.UnixMilli(1_760_000_000_000)

const contractRequest = `{"requestId":"r-1","op":"call_tool","tool":"k8s_list_pods","args":{"namespace":"sample-apps"},"deadline":1760000030000,"traceId":"1791903072.183579"}`

type harness struct {
	events  []string
	replies []string
	deps    BridgeDeps
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{}
	schema := json.RawMessage(`{"type":"object","properties":{}}`)
	read := mcpserver.Tool{Name: "k8s_list_pods", Description: "list", InputSchema: schema}
	write := mcpserver.Tool{Name: "k8s_restart_deployment", Description: "restart", InputSchema: schema, Write: true}
	h.deps = BridgeDeps{
		Registry: mcpserver.NewRegistry(true, read, write),
		Invoke: func(_ context.Context, tl mcpserver.Tool, _ json.RawMessage) mcpserver.Outcome {
			h.events = append(h.events, "invoke:"+tl.Name)
			return mcpserver.Outcome{Text: `"ok"`}
		},
		Reply: func(_ context.Context, _, body string) error {
			h.events = append(h.events, "reply")
			h.replies = append(h.replies, body)
			return nil
		},
		Remove: func(context.Context) error { h.events = append(h.events, "remove"); return nil },
		Now:    func() time.Time { return now },
	}
	return h
}

func (h *harness) run(t *testing.T, body string) {
	t.Helper()
	if err := HandleMessage(context.Background(), body, h.deps); err != nil {
		t.Fatal(err)
	}
}

func eq(t *testing.T, got, want any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Fatalf("got %s want %s", g, w)
	}
}

func withDeadline(ms int64) string {
	return strings.Replace(contractRequest, "1760000030000", strconv.FormatInt(ms, 10), 1)
}

func TestBridgeContractRequestAndReply(t *testing.T) {
	h := newHarness(t)
	h.run(t, contractRequest)
	eq(t, h.replies, []string{`{"requestId":"r-1","response":{"content":"\"ok\"","isError":false}}`})
}

func TestBridgeListTools(t *testing.T) {
	h := newHarness(t)
	h.deps.Registry = mcpserver.NewRegistry(false, mcpserver.Tool{Name: "k8s_list_pods", Description: "list",
		InputSchema: json.RawMessage(`{"type":"object"}`)}, mcpserver.Tool{Name: "w", Write: true})
	h.run(t, `{"requestId":"r-2","op":"list_tools","deadline":1760000001000}`)
	eq(t, h.replies, []string{`{"requestId":"r-2","response":{"tools":[{"name":"k8s_list_pods","description":"list","inputSchema":{"type":"object"}}]}}`})
	eq(t, h.events, []string{"reply", "remove"})
}

func TestBridgeExpiredAnsweredNotRun(t *testing.T) {
	h := newHarness(t)
	h.run(t, withDeadline(now.UnixMilli()-3000))
	eq(t, h.replies, []string{`{"requestId":"r-1","error":"expired"}`})
	eq(t, h.events, []string{"reply", "remove"})
}

func TestBridgeInsideSkewStillRuns(t *testing.T) {
	h := newHarness(t)
	h.run(t, withDeadline(now.UnixMilli()-1000))
	eq(t, h.events, []string{"invoke:k8s_list_pods", "reply", "remove"})
}

func TestBridgeWriteToolDeletedBeforeRun(t *testing.T) {
	h := newHarness(t)
	h.run(t, strings.Replace(contractRequest, "k8s_list_pods", "k8s_restart_deployment", 1))
	eq(t, h.events, []string{"remove", "invoke:k8s_restart_deployment", "reply"})
}

func TestBridgeReadToolDeletedAfterReply(t *testing.T) {
	h := newHarness(t)
	h.run(t, contractRequest)
	eq(t, h.events, []string{"invoke:k8s_list_pods", "reply", "remove"})
}

func TestBridgeWriteReplyFailureRanOnce(t *testing.T) {
	h := newHarness(t)
	h.deps.Reply = func(context.Context, string, string) error { return errors.New("send failed") }
	err := HandleMessage(context.Background(), strings.Replace(contractRequest, "k8s_list_pods", "k8s_restart_deployment", 1), h.deps)
	if err == nil {
		t.Fatal("want error")
	}
	eq(t, h.events, []string{"remove", "invoke:k8s_restart_deployment"})
}

func TestBridgeUnusableRequestRepliesWhenIDKnown(t *testing.T) {
	junk := newHarness(t)
	junk.run(t, "{not json")
	eq(t, junk.events, []string{"remove"})
	noID := newHarness(t)
	noID.run(t, `{"op":"list_tools","deadline":1}`)
	eq(t, noID.events, []string{"remove"})
	bad := newHarness(t)
	bad.run(t, `{"requestId":"r-3","op":"drop_tables","deadline":1760000001000}`)
	eq(t, bad.replies, []string{`{"requestId":"r-3","error":"bad op: drop_tables"}`})
	eq(t, bad.events, []string{"reply", "remove"})
}

func TestBridgeUnknownTool(t *testing.T) {
	h := newHarness(t)
	h.run(t, strings.Replace(contractRequest, "k8s_list_pods", "k8s_nope", 1))
	eq(t, h.replies, []string{`{"requestId":"r-1","error":"unknown tool: k8s_nope"}`})
}

func TestBridgeTraceIDIsCorrelationID(t *testing.T) {
	h := newHarness(t)
	var got string
	h.deps.Invoke = func(ctx context.Context, _ mcpserver.Tool, raw json.RawMessage) mcpserver.Outcome {
		got = string(raw)
		return mcpserver.Outcome{Text: "x"}
	}
	h.run(t, contractRequest)
	eq(t, got, `{"namespace":"sample-apps"}`)
}

func TestFitResponseFitsEnvelope(t *testing.T) {
	marker := regexp.MustCompile(`\\n\[truncated by the bridge: \d+ of \d+ bytes\]","isError":false\}\}$`)
	for _, unit := range []string{"\x01", "🔥", "a", "<"} {
		content := strings.Repeat(unit, 300_000)
		body, from := FitResponse("r-1", content, false)
		if len(body) > MaxResponseBytes || from != len(content) {
			t.Fatalf("%q: len %d from %d", unit, len(body), from)
		}
		if !marker.MatchString(body) || strings.Contains(body, `\u003c`) {
			t.Fatalf("%q: bad body tail %q", unit, body[len(body)-80:])
		}
	}
	body, from := FitResponse("r-1", strings.Repeat("a", 1<<20), false)
	if from != 1<<20 || !strings.Contains(body, " of 1048576 bytes]") || len(body) > 245760 {
		t.Fatalf("1MiB: from %d len %d", from, len(body))
	}
	small, from := FitResponse("r-1", "fine", true)
	if from != 0 || small != `{"requestId":"r-1","response":{"content":"fine","isError":true}}` {
		t.Fatalf("small: %s", small)
	}
}

func TestFitResponseNeverSplitsRune(t *testing.T) {
	body, _ := FitResponse("r", strings.Repeat("🔥", 300_000), false)
	var r sqsmcp.Reply
	if !utf8.ValidString(body) || json.Unmarshal([]byte(body), &r) != nil {
		t.Fatal("invalid body")
	}
	var res sqsmcp.ToolResult
	_ = json.Unmarshal(r.Response, &res)
	cut := res.Content[:strings.Index(res.Content, "\n[truncated")]
	if strings.ContainsRune(cut, utf8.RuneError) || len(cut)%4 != 0 {
		t.Fatalf("split rune: %d bytes", len(cut))
	}
}
