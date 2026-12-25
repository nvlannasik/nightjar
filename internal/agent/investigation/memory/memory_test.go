package memory

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/nvlannasik/nightjar/pkg/cache"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

var ctx = context.Background()

func redisMemory(t *testing.T) (*Conversation, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	port, _ := strconv.Atoi(mr.Port())
	c, err := cache.New(ctx, cache.Config{Host: mr.Host(), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return New(c), mr
}

func mustAppend(t *testing.T, m *Conversation, thread string, msg llm.Message) {
	t.Helper()
	if err := m.Append(ctx, thread, msg); err != nil {
		t.Fatal(err)
	}
}

func TestNoCacheFallsBackInProcess(t *testing.T) {
	m := New(nil)
	mustAppend(t, m, "t1", text("issue"))
	mustAppend(t, m, "t1", llm.Message{Role: "assistant", Content: llm.Content{Text: "ack"}})
	h, _ := m.Get(ctx, "t1")
	if len(h) != 2 || h[0].Content.Text != "issue" {
		t.Fatalf("history = %+v", h)
	}
	if ok, _ := m.HasRca(ctx, "t1"); ok {
		t.Fatal("rca set before mark")
	}
	_ = m.MarkRcaSent(ctx, "t1")
	_ = m.SetCluster(ctx, "t1", "dev")
	_ = m.SetVm(ctx, "t1", "vm1")
	_ = m.SetSkills(ctx, "t1", []string{"rca-format"})
	if ok, _ := m.HasRca(ctx, "t1"); !ok {
		t.Fatal("rca not tracked")
	}
	if c, _ := m.GetCluster(ctx, "t1"); c != "dev" {
		t.Fatalf("cluster %q", c)
	}
	_ = m.Clear(ctx, "t1")
	if h, _ := m.Get(ctx, "t1"); len(h) != 0 {
		t.Fatal("history survived clear")
	}
	if c, _ := m.GetCluster(ctx, "t1"); c != "" {
		t.Fatal("cluster binding survived clear")
	}
	if s, _ := m.GetSkills(ctx, "t1"); len(s) != 0 {
		t.Fatal("skills survived clear")
	}
	if v, _ := m.GetVm(ctx, "t1"); v != "" {
		t.Fatal("vm survived clear")
	}
}

func TestThreadsAreIsolated(t *testing.T) {
	m := New(nil)
	mustAppend(t, m, "a", text("issue A"))
	mustAppend(t, m, "b", text("issue B"))
	a, _ := m.Get(ctx, "a")
	b, _ := m.Get(ctx, "b")
	if a[0].Content.Text != "issue A" || b[0].Content.Text != "issue B" {
		t.Fatal("threads leaked into each other")
	}
}

func TestAppendKeepsIssuePastStorageCap(t *testing.T) {
	for name, m := range map[string]*Conversation{"inprocess": New(nil), "valkey": func() *Conversation { m, _ := redisMemory(t); return m }()} {
		t.Run(name, func(t *testing.T) {
			mustAppend(t, m, "t1", text("ORIGINAL ISSUE"))
			for i := range 60 {
				id := strconv.Itoa(i)
				mustAppend(t, m, "t1", toolUse(id))
				mustAppend(t, m, "t1", toolResult(id))
			}
			h, _ := m.Get(ctx, "t1")
			if h[0].Content.Text != "ORIGINAL ISSUE" || len(h) > 50 {
				t.Fatalf("first=%q len=%d", h[0].Content.Text, len(h))
			}
			assertPairing(t, h)
		})
	}
}

// The keys and TTLs are the TS ones: conv:/rca:/skills:/cluster:/vm: + threadId, 86400 s, and the
// stored conversation is plain JSON.stringify of the messages (string or block-array content).
func TestStoredKeysAndTTLsMatchTS(t *testing.T) {
	m, mr := redisMemory(t)
	mustAppend(t, m, "t1", text("issue"))
	mustAppend(t, m, "t1", toolUse("c1"))
	_ = m.MarkRcaSent(ctx, "t1")
	_ = m.SetSkills(ctx, "t1", []string{"rca-format", "oomkilled"})
	_ = m.SetCluster(ctx, "t1", "stg")
	_ = m.SetVm(ctx, "t1", "web1")
	for _, k := range []string{"conv:t1", "rca:t1", "skills:t1", "cluster:t1", "vm:t1"} {
		if !mr.Exists(k) {
			t.Fatalf("missing key %s (have %v)", k, mr.Keys())
		}
		if ttl := mr.TTL(k); ttl != 86400*time.Second {
			t.Fatalf("%s ttl = %v", k, ttl)
		}
	}
	got, _ := mr.Get("conv:t1")
	want := `[{"role":"user","content":"issue"},{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"k8s_list_pods","input":{}}]}]`
	if got != want {
		t.Fatalf("stored\n %s\nwant\n %s", got, want)
	}
	if s, _ := mr.Get("skills:t1"); s != `["rca-format","oomkilled"]` {
		t.Fatalf("skills json %s", s)
	}
	if v, _ := mr.Get("rca:t1"); v != "1" {
		t.Fatalf("rca value %q", v)
	}
	// A restarted pod reads it back.
	m2 := New(m.c)
	if c, _ := m2.GetCluster(ctx, "t1"); c != "stg" {
		t.Fatalf("cluster %q", c)
	}
	if s, _ := m2.GetSkills(ctx, "t1"); len(s) != 2 {
		t.Fatalf("skills %v", s)
	}
}

func TestClearDropsEveryKey(t *testing.T) {
	m, mr := redisMemory(t)
	mustAppend(t, m, "t1", text("x"))
	_ = m.MarkRcaSent(ctx, "t1")
	_ = m.SetSkills(ctx, "t1", []string{"a"})
	_ = m.SetCluster(ctx, "t1", "dev")
	_ = m.SetVm(ctx, "t1", "h")
	_ = m.Clear(ctx, "t1")
	if len(mr.Keys()) != 0 {
		t.Fatalf("left behind: %v", mr.Keys())
	}
}

func TestCorruptEntriesCostContextNotTheThread(t *testing.T) {
	m, mr := redisMemory(t)
	_ = mr.Set("conv:t1", "{not json")
	if h, err := m.Get(ctx, "t1"); err != nil || len(h) != 0 {
		t.Fatalf("corrupt conv: %v %v", h, err)
	}
	mustAppend(t, m, "t1", text("again")) // append must not wedge on the corrupt entry
	_ = mr.Set("skills:t1", "{not json")
	_ = mr.Set("skills:t2", `{"name":"rca-format"}`)
	_ = mr.Set("skills:t3", `["rca-format", 42, null]`)
	for id, want := range map[string]int{"t1": 0, "t2": 0, "t3": 1} {
		if s, _ := m.GetSkills(ctx, id); len(s) != want {
			t.Fatalf("%s skills = %v", id, s)
		}
	}
}

func TestEmptyVmIsAnUnbinding(t *testing.T) {
	m, _ := redisMemory(t)
	_ = m.SetVm(ctx, "t1", "")
	if v, _ := m.GetVm(ctx, "t1"); v != "" {
		t.Fatalf("vm %q", v)
	}
	if c, _ := m.GetCluster(ctx, "nope"); c != "" {
		t.Fatalf("cluster %q", c)
	}
}

func TestListAndInspectInProcess(t *testing.T) {
	m := New(nil)
	mustAppend(t, m, "1700000000.000100", text("old question"))
	mustAppend(t, m, "1700000500.000200", text("new question"))
	mustAppend(t, m, "1700000500.000200", llm.Message{Role: "assistant", Content: llm.Content{Text: "answer"}})
	_ = m.MarkRcaSent(ctx, "1700000500.000200")
	_ = m.SetSkills(ctx, "1700000500.000200", []string{"cluster-tour"})
	list, _ := m.List(ctx, 0)
	b, _ := json.Marshal(list)
	want := `[{"threadId":"1700000500.000200","messages":2,"ttlSeconds":null,"rcaSent":true,"skills":["cluster-tour"]},` +
		`{"threadId":"1700000000.000100","messages":1,"ttlSeconds":null,"rcaSent":false,"skills":[]}]`
	if string(b) != want {
		t.Fatalf("list\n %s\nwant\n %s", b, want)
	}
	th, _ := m.Inspect(ctx, "1700000500.000200")
	if th == nil || th.Messages[0].Content.Text != "new question" {
		t.Fatalf("inspect %+v", th)
	}
	if th, _ := m.Inspect(ctx, "9.9"); th != nil {
		t.Fatal("a thread with no conversation must be absent, not empty")
	}
}

func TestListAndInspectValkeyReportTTL(t *testing.T) {
	m, mr := redisMemory(t)
	mustAppend(t, m, "1700000000.000100", text("q"))
	_ = m.MarkRcaSent(ctx, "1700000000.000100")
	_ = m.SetSkills(ctx, "1700000000.000100", []string{"oomkilled"})
	_ = mr.Set("dedup:abc", "x")
	mr.SetTTL("conv:1700000000.000100", 4000*time.Second)
	list, _ := m.List(ctx, 0)
	if len(list) != 1 || list[0].ThreadID != "1700000000.000100" || list[0].Messages != 1 ||
		list[0].TTLSeconds == nil || *list[0].TTLSeconds != 4000 || !list[0].RcaSent || list[0].Skills[0] != "oomkilled" {
		t.Fatalf("list %+v", list)
	}
}

// reasoning is echoed back to DeepSeek; a Valkey round trip that drops it 400s the next round.
func TestReasoningSurvivesValkeyRoundTrip(t *testing.T) {
	m, mr := redisMemory(t)
	msg := llm.Message{Role: "assistant", Content: llm.Content{Blocks: []llm.ContentBlock{
		{Type: "text", Reasoning: "think first", Text: "answer"},
	}}}
	mustAppend(t, m, "t1", msg)
	got, _ := m.Get(ctx, "t1")
	if got[0].Content.Blocks[0].Reasoning != "think first" {
		t.Fatalf("reasoning lost: %+v", got)
	}
	raw, _ := mr.Get("conv:t1")
	if want := `[{"role":"assistant","content":[{"type":"text","text":"answer","reasoning":"think first"}]}]`; raw != want {
		t.Fatalf("stored %s", raw)
	}
	var back []llm.Message
	if err := json.Unmarshal([]byte(raw), &back); err != nil {
		t.Fatal(err)
	}
	b2, _ := json.Marshal(back)
	if string(b2) != raw {
		t.Fatalf("json round trip changed %s", b2)
	}
}

// A value TS wrote (real ConversationMemory, fake redis): thinking blocks, redacted_thinking, an
// empty tool_use input and a reasoning text. Go must read it, append, and leave the original
// messages' stored JSON byte-identical, or a replay to Claude 400s.
func TestTSThinkingBlocksSurviveGetAppend(t *testing.T) {
	raw, err := os.ReadFile("testdata/ts-conv-thinking.json")
	if err != nil {
		t.Fatal(err)
	}
	m, mr := redisMemory(t)
	if err := mr.Set("conv:t", string(raw)); err != nil {
		t.Fatal(err)
	}
	mustAppend(t, m, "t", llm.Message{Role: "assistant", Content: llm.Content{Text: "next"}})
	got, err := mr.Get("conv:t")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSuffix(string(raw), "]") + `,{"role":"assistant","content":"next"}]`
	if got != want {
		t.Fatalf("stored value changed\n got: %s\nwant: %s", got, want)
	}
}

func TestInProcessIsWhetherThereIsNoCache(t *testing.T) {
	if !New(nil).InProcess() {
		t.Error("no cache is in-process")
	}
	if m, _ := redisMemory(t); m.InProcess() {
		t.Error("a Valkey-backed conversation is not")
	}
}

// Past the limit the newest threads are the ones kept, whatever order the store lists its keys in.
func TestListKeepsTheNewestHundredInOrder(t *testing.T) {
	redis, _ := redisMemory(t)
	for name, m := range map[string]*Conversation{"valkey": redis, "in-process": New(nil)} {
		for i := range 120 {
			mustAppend(t, m, strconv.Itoa(1800000000+(i*7919)%120)+".000100", text("a"))
		}
		got, err := m.List(ctx, 0)
		if err != nil || len(got) != 100 {
			t.Fatalf("%s: %d threads, %v", name, len(got), err)
		}
		for i, s := range got {
			if want := strconv.Itoa(1800000119-i) + ".000100"; s.ThreadID != want {
				t.Fatalf("%s: at %d got %s, want %s", name, i, s.ThreadID, want)
			}
		}
	}
}

func TestListCountsMessagesAndSkipsACorruptWindow(t *testing.T) {
	m, mr := redisMemory(t)
	mustAppend(t, m, "1.1", text("a"))
	mustAppend(t, m, "1.1", llm.Message{Role: "assistant", Content: llm.Content{Blocks: []llm.ContentBlock{{Type: "text", Text: "b"}}}})
	if err := mr.Set("conv:2.2", "{not json"); err != nil {
		t.Fatal(err)
	}
	got, err := m.List(ctx, 0)
	if err != nil || len(got) != 1 || got[0].ThreadID != "1.1" || got[0].Messages != 2 || got[0].TTLSeconds == nil {
		t.Errorf("%+v %v", got, err)
	}
}

func TestCarriesToolResultIsAnyToolResultInAUserTurn(t *testing.T) {
	res := llm.ContentBlock{Type: "tool_result", ToolUseID: "c", Content: "x"}
	stamp := llm.ContentBlock{Type: "text", Text: "[EVIDENCE READ AT 2026-12-23T00:00:00Z]"}
	for name, c := range map[string]struct {
		m    llm.Message
		want bool
	}{
		"results then stamp": {llm.Message{Role: "user", Content: llm.Content{Blocks: []llm.ContentBlock{res, stamp}}}, true},
		"text only":          {llm.Message{Role: "user", Content: llm.Content{Blocks: []llm.ContentBlock{stamp}}}, false},
		"assistant":          {llm.Message{Role: "assistant", Content: llm.Content{Blocks: []llm.ContentBlock{res}}}, false},
	} {
		if CarriesToolResult(c.m) != c.want {
			t.Errorf("%s", name)
		}
	}
}

// The channel a thread lives in is what a question from outside Slack needs to answer in it: held beside the
// thread's other values, in either store, for as long as they are.
func TestAThreadRemembersItsChannelInEitherStoreAndClearDropsIt(t *testing.T) {
	m, mr := redisMemory(t)
	for name, c := range map[string]*Conversation{"valkey": m, "process": New(nil)} {
		if got, err := c.GetChannel(ctx, "t1"); err != nil || got != "" {
			t.Fatalf("%s: an unseen thread has no channel: %q %v", name, got, err)
		}
		if err := c.SetChannel(ctx, "t1", "C1"); err != nil {
			t.Fatal(err)
		}
		if got, _ := c.GetChannel(ctx, "t1"); got != "C1" {
			t.Fatalf("%s: channel %q", name, got)
		}
		if got, _ := c.GetChannel(ctx, "t2"); got != "" {
			t.Fatalf("%s: another thread's channel %q", name, got)
		}
	}
	if ttl := mr.TTL("channel:t1"); ttl != 86400*time.Second {
		t.Fatalf("ttl %v", ttl)
	}
	_ = m.Clear(ctx, "t1")
	if len(mr.Keys()) != 0 {
		t.Fatalf("left behind: %v", mr.Keys())
	}
}
