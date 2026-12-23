package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/pkg/cache"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

func withConversations(c ConversationReader) func(*Deps) {
	return func(d *Deps) { d.Conversations = c }
}

func user(text string) llm.Message {
	return llm.Message{Role: "user", Content: llm.Content{Text: text}}
}

func blocks(role string, b ...llm.ContentBlock) llm.Message {
	return llm.Message{Role: role, Content: llm.Content{Blocks: b}}
}

func appendAll(t *testing.T, m *memory.Conversation, thread string, msgs ...llm.Message) {
	t.Helper()
	for _, msg := range msgs {
		if err := m.Append(context.Background(), thread, msg); err != nil {
			t.Fatal(err)
		}
	}
}

func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err, body)
	}
	return v
}

func TestListThreadsInProcessNewestFirstWithIncident(t *testing.T) {
	m := memory.New(nil)
	for _, ts := range []string{"1800000100.000100", "1800000300.000100", "1800000200.000100"} {
		appendAll(t, m, ts, user("alert"), user("more"))
	}
	if err := m.SetSkills(context.Background(), "1800000300.000100", []string{"oom"}); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, withConversations(m))
	r.inc.byThread = map[string]incidents.ThreadIncident{"1800000300.000100": {ID: 42, Alertname: "Crash", Severity: ptr("critical"), Resolved: true}}
	code, body := r.getDev("/memory/threads")
	if code != 200 {
		t.Fatal(code, body)
	}
	out := decode[gen.ListThreads200JSONResponse](t, body)
	got := []string{}
	for _, it := range out.Items {
		got = append(got, it.ThreadTs)
	}
	if strings.Join(got, ",") != "1800000300.000100,1800000200.000100,1800000100.000100" || !out.InMemory {
		t.Errorf("%v in_memory=%v", got, out.InMemory)
	}
	first := out.Items[0]
	if first.Messages != 2 || first.TtlSeconds != nil || first.RcaSent || len(first.Skills) != 1 || first.Incident == nil || first.Incident.Id != 42 || !first.Incident.Resolved {
		t.Errorf("%+v", first)
	}
	if out.Items[1].Incident != nil {
		t.Error("a thread with no incident has none")
	}
	if !strings.Contains(body, `"ttl_seconds":null`) || !strings.Contains(body, `"incident":null`) {
		t.Errorf("in-process has no TTL, and nothing is absent: %s", body)
	}
	if len(r.inc.threadsAsk) != 1 || len(r.inc.threadsAsk[0]) != 3 {
		t.Errorf("one lookup for all: %v", r.inc.threadsAsk)
	}
}

func TestListThreadsIsAtMostOneHundred(t *testing.T) {
	m := memory.New(nil)
	for i := range 120 {
		appendAll(t, m, fmt.Sprintf("%d.000100", 1800000000+i), user("a"))
	}
	r := newRig(t, withConversations(m))
	code, body := r.getDev("/memory/threads")
	if out := decode[gen.ListThreads200JSONResponse](t, body); code != 200 || len(out.Items) != 100 {
		t.Errorf("%d: %d items", code, len(out.Items))
	}
}

func TestListThreadsEmptyIsAnEmptyList(t *testing.T) {
	r := newRig(t, withConversations(memory.New(nil)))
	if code, body := r.getDev("/memory/threads"); code != 200 || !strings.Contains(body, `"items":[]`) {
		t.Errorf("%d %s", code, body)
	}
}

// valkey is a conversation store on a fake Valkey whose every command can be slowed, failed or held.
type valkey struct {
	cache.Client
	delay time.Duration
	fail  error
	hold  bool // block until the context ends
	cmds  atomic.Int64
}

func (v *valkey) gate(ctx context.Context) error {
	v.cmds.Add(1)
	if v.hold {
		<-ctx.Done()
		return ctx.Err()
	}
	time.Sleep(v.delay)
	return v.fail
}

func (v *valkey) Get(ctx context.Context, k string) (string, bool, error) {
	if err := v.gate(ctx); err != nil {
		return "", false, err
	}
	return v.Client.Get(ctx, k)
}

func (v *valkey) TTL(ctx context.Context, k string) (int64, error) {
	if err := v.gate(ctx); err != nil {
		return 0, err
	}
	return v.Client.TTL(ctx, k)
}

func (v *valkey) Exists(ctx context.Context, k string) (bool, error) {
	if err := v.gate(ctx); err != nil {
		return false, err
	}
	return v.Client.Exists(ctx, k)
}

func (v *valkey) Scan(ctx context.Context, cur uint64, match string, n int64) (uint64, []string, error) {
	if err := v.gate(ctx); err != nil {
		return 0, nil, err
	}
	return v.Client.Scan(ctx, cur, match, n)
}

func newValkey(t *testing.T) (*valkey, *memory.Conversation) {
	t.Helper()
	mr := miniredis.RunT(t)
	c, err := cache.New(context.Background(), cache.Config{Host: mr.Host(), Port: mustPort(t, mr)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	v := &valkey{Client: c}
	return v, memory.New(v)
}

func mustPort(t *testing.T, mr *miniredis.Miniredis) int {
	t.Helper()
	p, err := strconv.Atoi(mr.Port())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestListThreadsInValkeyHasATTLAndIsNotInMemory(t *testing.T) {
	_, m := newValkey(t)
	appendAll(t, m, "1800000100.000100", user("alert"))
	r := newRig(t, withConversations(m))
	code, body := r.getDev("/memory/threads")
	out := decode[gen.ListThreads200JSONResponse](t, body)
	if code != 200 || out.InMemory || len(out.Items) != 1 || out.Items[0].TtlSeconds == nil || *out.Items[0].TtlSeconds < 86000 {
		t.Errorf("%d %s", code, body)
	}
}

func TestListThreadsWhenValkeyFailsIs503(t *testing.T) {
	v, m := newValkey(t)
	appendAll(t, m, "1800000100.000100", user("alert"))
	v.fail = errors.New("connection refused")
	r := newRig(t, withConversations(m))
	code, body := r.getDev("/memory/threads")
	if code != 503 || strings.Contains(body, "refused") {
		t.Errorf("%d %s", code, body)
	}
}

func TestAValkeyThatHangsIsGivenUpOnInsideTheRequest(t *testing.T) {
	v, m := newValkey(t)
	v.hold = true
	defer func(d time.Duration) { valkeyWait = d }(valkeyWait)
	valkeyWait = 50 * time.Millisecond
	r := newRig(t, withConversations(m))
	start := time.Now()
	if code, _ := r.getDev("/memory/threads"); code != 503 || time.Since(start) > 2*time.Second {
		t.Errorf("%d after %v", code, time.Since(start))
	}
	if code, _ := r.getDev("/memory/threads/1800000100.000100"); code != 503 {
		t.Errorf("a thread read gives up too: %d", code)
	}
}

// The worst case of the listing, measured: 100 threads, each inspected one by one (a read of the window, its TTL,
// the RCA flag and the skills), at 2 ms a command.
func TestListThreadsOfAHundredFitsTheValkeyBudgetWithoutAPipeline(t *testing.T) {
	v, m := newValkey(t)
	for i := range 100 {
		appendAll(t, m, fmt.Sprintf("%d.000100", 1800000000+i), user("alert"))
	}
	v.delay = 2 * time.Millisecond
	v.cmds.Store(0)
	r := newRig(t, withConversations(m))
	start := time.Now()
	code, body := r.getDev("/memory/threads")
	took := time.Since(start)
	t.Logf("100 threads: %d commands, %v", v.cmds.Load(), took)
	if code != 200 || len(decode[gen.ListThreads200JSONResponse](t, body).Items) != 100 {
		t.Fatal(code)
	}
	if took > valkeyWait {
		t.Errorf("%v is over the %v Valkey budget: it needs a pipeline", took, valkeyWait)
	}
}

func TestListThreadsStoreFailureOfTheIncidentLookupIs503(t *testing.T) {
	m := memory.New(nil)
	appendAll(t, m, "1800000100.000100", user("a"))
	r := newRig(t, withConversations(m))
	r.inc.failAt = "ThreadIncidents"
	if code, _ := r.getDev("/memory/threads"); code != 503 {
		t.Errorf("%d", code)
	}
}

func TestThreadsWithoutAConversationStoreIs503(t *testing.T) {
	r := newRig(t)
	if code, _ := r.getDev("/memory/threads"); code != 503 {
		t.Errorf("%d", code)
	}
}

const ts1 = "1800000100.000100"

func TestGetThreadRolesAsTSWho(t *testing.T) {
	m := memory.New(nil)
	appendAll(t, m, ts1,
		user("the alert"),
		blocks("assistant", llm.ContentBlock{Type: "text", Text: "checking"}, llm.ContentBlock{Type: "tool_use", ID: "c1", Name: "k8s_get_pods", Input: map[string]any{"ns": "apps"}}),
		blocks("user", llm.ContentBlock{Type: "tool_result", ToolUseID: "c1", Content: "pod-a Running"}),
		blocks("user", llm.ContentBlock{Type: "text", Text: "thanks"}),
		blocks("user", llm.ContentBlock{Type: "tool_result", ToolUseID: "c1", Content: "x"}, llm.ContentBlock{Type: "text", Text: "and"}), // not only results: the person
		blocks("assistant", llm.ContentBlock{Type: "thinking", Thinking: "secret chain"}, llm.ContentBlock{Type: "text", Text: "done"}),
		blocks("user"), // no blocks at all: not a tool talking
	)
	r := newRig(t, withConversations(m))
	r.inc.byThread = map[string]incidents.ThreadIncident{ts1: {ID: 7, Alertname: "Crash"}}
	code, body := r.getDev("/memory/threads/" + ts1)
	if code != 200 {
		t.Fatal(code, body)
	}
	th := decode[gen.Thread](t, body)
	var roles []string
	for _, msg := range th.Messages {
		roles = append(roles, string(msg.Role))
	}
	if strings.Join(roles, ",") != "user,agent,tool,user,user,agent,user" {
		t.Errorf("roles: %v", roles)
	}
	if !th.Held || th.Incident == nil || th.Incident.Id != 7 || th.ThreadTs != ts1 {
		t.Errorf("%+v", th)
	}
	a := th.Messages[1]
	if len(a.Texts) != 1 || a.Texts[0] != "checking" || len(a.Calls) != 1 || a.Calls[0].Name != "k8s_get_pods" || a.Calls[0].Input != `{"ns":"apps"}` {
		t.Errorf("agent turn: %+v", a)
	}
	if th.Messages[0].Texts[0] != "the alert" || len(th.Messages[2].Results) != 1 || th.Messages[2].Results[0].Size != len("pod-a Running") {
		t.Errorf("%+v %+v", th.Messages[0], th.Messages[2])
	}
	if o := th.Messages[5].Other; len(o) != 1 || o[0] != "thinking" || strings.Contains(body, "secret chain") {
		t.Errorf("a block that is none of these is named, never shown: %v", o)
	}
	for _, want := range []string{`"calls":[]`, `"results":[]`, `"other":[]`, `"texts":[]`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing: a list is [] never null", want)
		}
	}
}

// F1, on the response body itself: a result leaves as its size and first line; a call's input as at most 300.
func TestGetThreadCutsToolResultsAndInputsInTheBody(t *testing.T) {
	m := memory.New(nil)
	secret := "SECRET-SECOND-LINE data: password=hunter2"
	long := strings.Repeat("x", 159) + "TAIL-OF-A-LONG-FIRST-LINE"
	in := map[string]any{"blob": strings.Repeat("y", 2048) + "END-OF-INPUT"}
	appendAll(t, m, ts1, user("go"),
		blocks("assistant", llm.ContentBlock{Type: "tool_use", ID: "c1", Name: "k8s_get_secret", Input: in}),
		blocks("user",
			llm.ContentBlock{Type: "tool_result", ToolUseID: "c1", Content: "first line\n" + secret + "\nthird line"},
			llm.ContentBlock{Type: "tool_result", ToolUseID: "c2", Content: long}))
	r := newRig(t, withConversations(m))
	code, body := r.getDev("/memory/threads/" + ts1)
	if code != 200 {
		t.Fatal(code, body)
	}
	for _, leak := range []string{"SECRET-SECOND-LINE", "hunter2", "third line", "END-OF-INPUT", "TAIL-OF-A-LONG"} {
		if strings.Contains(body, leak) {
			t.Errorf("%q left the agent: %s", leak, body)
		}
	}
	th := decode[gen.Thread](t, body)
	call := th.Messages[1].Calls[0]
	if n := len([]rune(call.Input)); n != 300 || !strings.HasSuffix(call.Input, "…") || !strings.HasPrefix(call.Input, `{"blob":"yyy`) {
		t.Errorf("input is %d characters: %q", n, call.Input[:20])
	}
	res := th.Messages[2].Results
	wantSize := len("first line\n" + secret + "\nthird line")
	if res[0].Size != wantSize || res[0].FirstLine != "first line" {
		t.Errorf("%+v", res[0])
	}
	if n := len([]rune(res[1].FirstLine)); n != 160 || !strings.HasSuffix(res[1].FirstLine, "…") || res[1].Size != 159+len("TAIL-OF-A-LONG-FIRST-LINE") {
		t.Errorf("long first line: %d characters, size %d", n, res[1].Size)
	}
}

func TestGetThreadSizeIsInCharactersNotBytes(t *testing.T) {
	m := memory.New(nil)
	appendAll(t, m, ts1, user("go"), blocks("user", llm.ContentBlock{Type: "tool_result", ToolUseID: "c", Content: "héllo wörld"}))
	r := newRig(t, withConversations(m))
	_, body := r.getDev("/memory/threads/" + ts1)
	if s := decode[gen.Thread](t, body).Messages[1].Results[0].Size; s != 11 {
		t.Errorf("size %d", s)
	}
}

func TestGetThreadThatHoldsNothingIsHeldFalseAndStillNamesItsIncident(t *testing.T) {
	r := newRig(t, withConversations(memory.New(nil)))
	r.inc.byThread = map[string]incidents.ThreadIncident{ts1: {ID: 9, Alertname: "Crash", Severity: ptr("warning")}}
	code, body := r.getDev("/memory/threads/" + ts1)
	if code != 200 {
		t.Fatal(code, body)
	}
	for _, want := range []string{`"held":false`, `"messages":[]`, `"skills":[]`, `"ttl_seconds":null`, `"rca_sent":false`, `"alertname":"Crash"`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing from %s", want, body)
		}
	}
	r2 := newRig(t, withConversations(memory.New(nil)))
	if _, b := r2.getDev("/memory/threads/" + ts1); !strings.Contains(b, `"incident":null`) {
		t.Errorf("no incident either: %s", b)
	}
}

// countingConv counts reads, to prove a refusal makes none.
type countingConv struct {
	ConversationReader
	n atomic.Int64
}

func (c *countingConv) Inspect(ctx context.Context, th string) (*memory.ThreadMemory, error) {
	c.n.Add(1)
	return c.ConversationReader.Inspect(ctx, th)
}

func TestGetThreadWithAMalformedTsIs404WithoutARead(t *testing.T) {
	c := &countingConv{ConversationReader: memory.New(nil)}
	r := newRig(t, withConversations(c))
	for _, ts := range []string{"abc", "1800000100", "1800000100.", ".5", "1234567890123.1", "1.1234567890", "1.1x", "1.1%0a", "-1.1", "1e5.1"} {
		if code, body := r.getDev("/memory/threads/" + ts); code != 404 || !strings.Contains(body, `"not_found"`) {
			t.Errorf("%q: %d %s", ts, code, body)
		}
	}
	if code, _ := r.getDev("/memory/threads/123456789012.123456789"); code != 200 {
		t.Errorf("the longest valid ts: %d", code)
	}
	if len(r.inc.threadsAsk) != 1 || c.n.Load() != 1 {
		t.Errorf("only the valid ts was read: %d reads, %d lookups", c.n.Load(), len(r.inc.threadsAsk))
	}
}

func TestGetThreadFailures(t *testing.T) {
	v, m := newValkey(t)
	appendAll(t, m, ts1, user("a"))
	v.fail = errors.New("boom")
	r := newRig(t, withConversations(m))
	if code, _ := r.getDev("/memory/threads/" + ts1); code != 503 {
		t.Errorf("valkey: %d", code)
	}
	v.fail = nil
	r.inc.failAt = "ThreadIncidents"
	if code, _ := r.getDev("/memory/threads/" + ts1); code != 503 {
		t.Errorf("postgres: %d", code)
	}
}
