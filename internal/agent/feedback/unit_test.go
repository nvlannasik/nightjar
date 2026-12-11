package feedback

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// ---- the buttons (app/feedback.test.ts) ----

type fakeHost struct {
	allowed bool
	rc      string
	rcErr   error
	store   incidents.FeedbackResult
	stored  []incidents.Feedback
	ids     []int64
}

func (h *fakeHost) MayUseAgent(string) bool                            { return h.allowed }
func (h *fakeHost) RootCauseOf(context.Context, int64) (string, error) { return h.rc, h.rcErr }
func (h *fakeHost) StoreFeedback(_ context.Context, id int64, fb incidents.Feedback) (incidents.FeedbackResult, error) {
	h.ids, h.stored = append(h.ids, id), append(h.stored, fb)
	return h.store, nil
}

func click(confirmed bool, value string) Click {
	return Click{User: "U1", Channel: "C1", TS: "9.9", ThreadTS: "1.1", Text: "resolved", Value: value, Confirmed: confirmed}
}

func harness(h *fakeHost) (*Flow, *slackx.Fake) {
	p := &slackx.Fake{}
	return &Flow{Host: h, Poster: p}, p
}

func TestConfirmStoresTheIncidentsOwnRootCauseOnce(t *testing.T) {
	h := &fakeHost{allowed: true, rc: "pool exhausted", store: incidents.FeedbackStored}
	fl, p := harness(h)
	fl.Handle(context.Background(), click(true, "42"))
	if len(h.stored) != 1 || h.ids[0] != 42 {
		t.Fatalf("stored %v ids %v", h.stored, h.ids)
	}
	fb := h.stored[0]
	if *fb.ConfirmedRootCause != "pool exhausted" || fb.ActionTaken != nil || fb.SlackUser != "U1" || fb.TriggerKey != "button:rca-confirm" || fb.Outcome != "resolved" ||
		fb.RawExcerpt != "one-click confirmation on the resolve message" {
		t.Fatalf("feedback %+v", fb)
	}
	up := p.Of("update")
	if len(up) != 1 || up[0].TS != "9.9" || up[0].Text != "resolved" || !strings.Contains(up[0].Blocks, "<@U1> confirmed the RCA") {
		t.Fatalf("update %+v", up)
	}
}

func TestPersonWithoutStandingStoresNothing(t *testing.T) {
	h := &fakeHost{rc: "x"}
	fl, p := harness(h)
	fl.Handle(context.Background(), click(true, "42"))
	if len(h.stored) != 0 || len(p.Of("update")) != 0 || len(p.Of("ephemeral")) != 1 {
		t.Fatalf("stored %d calls %v", len(h.stored), p.Calls())
	}
	if e := p.Of("ephemeral")[0]; e.Text != "Only people allowed to use the agent can confirm an RCA." || e.User != "U1" || e.ThreadTS != "1.1" {
		t.Fatalf("%+v", e)
	}
}

func TestNoRootCauseOrFailedStoreLeavesTheButtons(t *testing.T) {
	for name, h := range map[string]*fakeHost{
		"none":   {allowed: true},
		"failed": {allowed: true, rc: "x", store: incidents.FeedbackFailed},
	} {
		fl, p := harness(h)
		fl.Handle(context.Background(), click(true, "42"))
		if len(p.Of("update")) != 0 || len(p.Of("ephemeral")) != 1 {
			t.Errorf("%s: %v", name, p.Calls())
		}
	}
	h := &fakeHost{allowed: true}
	fl, p := harness(h)
	fl.Handle(context.Background(), click(true, "7"))
	if got := p.Of("ephemeral")[0].Text; got != "Incident #7 has no stored root cause to confirm — mention me with `learn` and say what it was." {
		t.Fatal(got)
	}
}

func TestLookupErrorIsLoggedNotShown(t *testing.T) {
	h := &fakeHost{allowed: true, rcErr: errors.New("db down")}
	fl, p := harness(h)
	fl.Handle(context.Background(), click(true, "42"))
	if len(p.Calls()) != 0 {
		t.Fatal(p.Calls())
	}
}

func TestSomethingElseStoresNothingAndAsksInTheThread(t *testing.T) {
	h := &fakeHost{allowed: true, rc: "x"}
	fl, p := harness(h)
	fl.Handle(context.Background(), click(false, "42"))
	post := p.Of("post")
	if len(h.stored) != 0 || len(post) != 1 || post[0].ThreadTS != "1.1" || !strings.Contains(post[0].Text, "learn") || len(p.Of("update")) != 1 {
		t.Fatalf("%v", p.Calls())
	}
	if want := "<@U1> what was the real cause? Say it in this thread and mention me with `learn` (or react :white_check_mark: on the message that says it) — I'll remember that instead of my RCA."; post[0].Text != want {
		t.Fatal(post[0].Text)
	}
}

func TestThreadFallsBackToTheMessageTs(t *testing.T) {
	fl, p := harness(&fakeHost{allowed: true, rc: "x"})
	c := click(false, "42")
	c.ThreadTS = ""
	fl.Handle(context.Background(), c)
	if got := p.Of("post")[0].ThreadTS; got != "9.9" {
		t.Fatal(got)
	}
}

func TestMalformedClickDoesNothing(t *testing.T) {
	for _, v := range []string{"abc", "", "0", "-3", "1.5", "NaN", "Infinity", "1e30"} {
		fl, p := harness(&fakeHost{allowed: true, rc: "x"})
		fl.Handle(context.Background(), click(true, v))
		if len(p.Calls()) != 0 {
			t.Errorf("value %q: %v", v, p.Calls())
		}
	}
	fl, p := harness(&fakeHost{allowed: true, rc: "x"})
	c := click(true, "42")
	c.User = ""
	fl.Handle(context.Background(), c)
	if len(p.Calls()) != 0 {
		t.Fatal("no user")
	}
}

// ---- NegatedDecline (the one copy) ----

func TestNegatedDeclineIsTheSharedCopy(t *testing.T) {
	for _, in := range []string{"jangan lupa", "Jangan Lupa", "don't forget", "DON’T SKIP", "dont skip"} {
		if !NegatedDecline.MatchString(in) {
			t.Errorf("%q should match", in)
		}
	}
	if NegatedDecline.MatchString("jangan") {
		t.Error("bare jangan is a decline word, not negated")
	}
}

// ---- learnFromThread (learn-flow.test.ts) ----

type learnStore struct {
	id       int64
	idErr    error
	res      incidents.FeedbackResult
	storeErr error
	stored   []incidents.Feedback
	lookups  int
}

func (s *learnStore) FindIncidentByThread(context.Context, string, string) (int64, error) {
	s.lookups++
	return s.id, s.idErr
}
func (s *learnStore) StoreFeedback(_ context.Context, _ int64, fb incidents.Feedback) (incidents.FeedbackResult, error) {
	s.stored = append(s.stored, fb)
	return s.res, s.storeErr
}

type fakeLLM struct {
	reply string
	err   error
	calls int
	msgs  []wire.Message
	sys   string
}

func (f *fakeLLM) Chat(_ context.Context, msgs []wire.Message, _ []wire.ToolDefinition, sys string) (llm.Response, error) {
	f.calls++
	f.msgs, f.sys = msgs, sys
	return llm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: f.reply}}, StopReason: "end_turn"}}, f.err
}

const botRCA = `{"confirmed_root_cause":"Certificate workload-cert was renewed but workload-tls was not reloaded","action_taken":null,"outcome":"unknown"}`

func learn(t *testing.T, st *learnStore, human, extraction string) (string, *fakeLLM) {
	t.Helper()
	m := &fakeLLM{reply: extraction}
	reply, err := NewLearner(st, m, nil, nil).Learn(context.Background(), "C1", "1.1", "U1", "2.2", "transcript", human)
	if err != nil {
		t.Fatal(err)
	}
	return reply, m
}

func TestNothingAHumanStatedMeansNoExtraction(t *testing.T) {
	st := &learnStore{id: 208, res: incidents.FeedbackStored}
	reply, m := learn(t, st, "", botRCA)
	if m.calls != 0 || len(st.stored) != 0 || !strings.Contains(strings.ToLower(reply), "nothing a human") {
		t.Fatalf("calls %d stored %d reply %q", m.calls, len(st.stored), reply)
	}
	if _, m = learn(t, st, "  \n", botRCA); m.calls != 0 {
		t.Fatal("whitespace is nothing")
	}
}

func TestExtractionLiftedFromTheBotIsNotStored(t *testing.T) {
	st := &learnStore{id: 208, res: incidents.FeedbackStored}
	reply, _ := learn(t, st, "looks fine to me, nothing to do", botRCA)
	if len(st.stored) != 0 || !strings.Contains(strings.ToLower(reply), "my own messages") {
		t.Fatalf("stored %d reply %q", len(st.stored), reply)
	}
}

func TestACauseTheHumanStatedIsLearned(t *testing.T) {
	st := &learnStore{id: 208, res: incidents.FeedbackStored}
	reply, m := learn(t, st, "it was ORDER_RESPONSE_VERSION=2 on orders-api, set it back to 1",
		`{"confirmed_root_cause":"orders-api returned v2 bodies (ORDER_RESPONSE_VERSION=2)","action_taken":"set ORDER_RESPONSE_VERSION back to 1","outcome":"resolved"}`)
	if len(st.stored) != 1 || m.sys != ExtractionSystem || !strings.HasSuffix(m.msgs[0].Content.Text, "---\ntranscript") {
		t.Fatalf("stored %d sys %q", len(st.stored), m.sys)
	}
	fb := st.stored[0]
	if fb.SlackUser != "U1" || fb.TriggerKey != "2.2" || fb.RawExcerpt != "transcript" || fb.Outcome != "resolved" {
		t.Fatalf("%+v", fb)
	}
	want := "📚 *Learned* — I'll recall this on future similar incidents:\n" +
		"• Root cause: orders-api returned v2 bodies (ORDER_RESPONSE_VERSION=2)\n" +
		"• Action taken: set ORDER_RESPONSE_VERSION back to 1\n" +
		"• Outcome: `resolved`\n" +
		"_Got it wrong? Correct it in the thread and mention me with `learn` again._"
	if reply != want {
		t.Fatalf("reply %q", reply)
	}
}

func TestLearnReplies(t *testing.T) {
	good := `{"confirmed_root_cause":"the database was down","action_taken":null,"outcome":"mitigated"}`
	cases := []struct {
		name, human, extraction, want string
		st                            *learnStore
	}{
		{"unlinked", "x are twelve chars", good, "🤷 This thread isn't linked to a stored incident — I can only learn from alert threads I investigated (and stored).", &learnStore{}},
		{"unparseable", "something a human said", "no json", "🤷 I couldn't find a concrete conclusion in this thread yet. State the actual root cause / action taken in the thread, then mention me with `learn` again.", &learnStore{id: 1}},
		{"duplicate", "something a human said", good, "📚 Already learned from this exact trigger.", &learnStore{id: 1, res: incidents.FeedbackDuplicate}},
		{"failed", "something a human said", good, "⚠️ Failed to store the feedback — check the agent logs.", &learnStore{id: 1, res: incidents.FeedbackFailed}},
		// an error with a zero result is a failure too, never "📚 Learned"
		{"store error", "something a human said", good, "⚠️ Failed to store the feedback — check the agent logs.", &learnStore{id: 1, storeErr: errors.New("db down")}},
	}
	for _, c := range cases {
		if got, _ := learn(t, c.st, c.human, c.extraction); got != c.want {
			t.Errorf("%s: %q", c.name, got)
		}
	}
	st := &learnStore{id: 1, res: incidents.FeedbackStored}
	got, _ := learn(t, st, "db maintenance", good)
	if !strings.Contains(got, "• Action taken: _not stated_\n• Outcome: `mitigated`") {
		t.Fatal(got)
	}
}

func TestLearnErrorsPropagate(t *testing.T) {
	boom := errors.New("boom")
	if _, err := NewLearner(&learnStore{idErr: boom}, &fakeLLM{}, nil, nil).Learn(context.Background(), "C", "1", "U", "2", "t", "h"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, err := NewLearner(&learnStore{id: 1}, &fakeLLM{err: boom}, nil, nil).Learn(context.Background(), "C", "1", "U", "2", "t", "human words here"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
}

func TestAutoPostmortemOnlyForAnAssessedListedSeverity(t *testing.T) {
	list := []string{"critical"}
	if sev, ok := AutoPostmortem(3, "Critical", list); !ok || sev != "critical" {
		t.Fatal(sev, ok)
	}
	if _, ok := AutoPostmortem(4, "high", list); ok {
		t.Fatal("not on the list")
	}
	if _, ok := AutoPostmortem(0, "critical", list); ok {
		t.Fatal("no incident id")
	}
	if _, ok := AutoPostmortem(5, "", list); ok {
		t.Fatal("unassessed")
	}
	if _, ok := AutoPostmortem(5, "critical", nil); ok {
		t.Fatal("feature off")
	}
}

// 2^63 is past int64: a button value of it is refused, never converted to a negative id.
func TestAButtonValueAtTheInt64CeilingIsRefused(t *testing.T) {
	h := &fakeHost{allowed: true, rc: "x", store: incidents.FeedbackStored}
	fl, p := harness(h)
	for _, v := range []string{"9223372036854775808", "9223372036854775807"} { // both are 2^63 as a float64
		fl.Handle(context.Background(), click(true, v))
	}
	if len(h.stored) != 0 || len(p.Calls()) != 0 {
		t.Fatalf("stored %v ids %v calls %v", h.stored, h.ids, p.Calls())
	}
}
