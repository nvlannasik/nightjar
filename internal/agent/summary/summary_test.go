package summary

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

type fakeLLM struct {
	out    string
	err    error
	prompt string
	system string
	route  string
	thread string
	calls  int
}

func (f *fakeLLM) Chat(ctx context.Context, m []wire.Message, tools []wire.ToolDefinition, system string) (llm.Response, error) {
	f.calls++
	f.prompt, f.system = m[0].Content.Text, system
	if rc := llm.RouteOf(ctx); rc != nil {
		f.route = rc.Route
	}
	f.thread = logger.CorrelationID(ctx)
	if tools != nil {
		return llm.Response{}, errors.New("the call is tool-less")
	}
	if f.err != nil {
		return llm.Response{}, f.err
	}
	return llm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: f.out}}, Usage: &wire.TokenUsage{InputTokens: 11, OutputTokens: 3}}, Backend: "b", Route: "light", Model: "m"}, nil
}

func rca(conf, extra string) string {
	return "*⚡ TL;DR*\norders-api is killed at its memory limit.\n\n*📍 Root Cause*\norders-api in shop hits its 256Mi limit on node-b. " + extra + "\n\n*📈 Confidence:* `" + conf + "`"
}

type rig struct {
	pool *pgxpool.Pool
	fake *fakeLLM
	s    *Summarizer
	st   *Store
}

func newRig(t *testing.T, out string) rig {
	pool := testPool(t)
	f := &fakeLLM{out: out}
	st := NewStore(pool)
	return rig{pool, f, New(llm.Masking(f), nil, usage.New(pool), st), st}
}

func (r rig) incident(t *testing.T, ago int, analysis string) int64 {
	id := insert(t, r.pool, ago, analysis, nil)
	if _, err := r.pool.Exec(context.Background(), `UPDATE incidents SET thread_ts = $2, cluster = 'dev', group_labels = '{"pod":"orders-api-7d9f"}' WHERE id = $1`, id, fmt.Sprintf("1700000000.%06d", id)); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSummarizeSavesBothOnTheLightLaneAndAccountsUnderTheThread(t *testing.T) {
	r := newRig(t, "```json\n{\"headline\":\"orders-api runs out of memory on node-b.\",\"cause\":{\"label\":\"orders-api memory limit\"}}\n```")
	id := r.incident(t, 0, rca("high", "Reached from 10.1.2.3."))
	if err := r.s.Summarize(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	h, c := read(t, r.pool, id)
	if h == nil || *h != "orders-api runs out of memory on node-b" || c == nil {
		t.Fatalf("headline %v cause %v", h, c)
	}
	if r.fake.route != llm.RouteLight || r.fake.thread == "" || r.fake.system == "" {
		t.Fatalf("route %q thread %q", r.fake.route, r.fake.thread)
	}
	if strings.Contains(r.fake.prompt, "10.1.2.3") {
		t.Fatal("an address left unmasked")
	}
	var n int
	_ = r.pool.QueryRow(context.Background(), `SELECT count(*) FROM llm_usage WHERE thread_ts = $1 AND input_tokens = 11`, fmt.Sprintf("1700000000.%06d", id)).Scan(&n)
	if n != 1 {
		t.Fatalf("%d usage rows under the thread", n)
	}
}

func TestSummarizeMakesNoCallForAChildOrAnIncidentWithoutAnAnalysis(t *testing.T) {
	r := newRig(t, `{"headline":"x"}`)
	parent := r.incident(t, 0, rca("high", ""))
	child := insert(t, r.pool, 0, rca("high", ""), &parent)
	merged := r.incident(t, 0, "Merged into incident 3")
	empty := r.incident(t, 0, "Pods are restarting, nothing more is known.")
	for _, id := range []int64{child, merged, empty} {
		if err := r.s.Summarize(context.Background(), id); err != nil {
			t.Fatalf("incident %d: %v", id, err)
		}
	}
	if r.fake.calls != 0 {
		t.Fatalf("%d calls", r.fake.calls)
	}
}

func TestSummarizeGivesNoCauseOnLowConfidenceOrAskedInput(t *testing.T) {
	r := newRig(t, `{"headline":"orders-api runs out of memory","cause":{"label":"orders-api memory limit"}}`)
	a := r.incident(t, 0, rca("low", ""))
	b := r.incident(t, 0, rca("high", "Can you confirm which namespace this is?"))
	for _, id := range []int64{a, b} {
		if err := r.s.Summarize(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		if h, c := read(t, r.pool, id); h == nil || c != nil {
			t.Fatalf("incident %d: headline %v cause %v", id, h, c)
		}
	}
}

func TestTheCausesOfferedAreTheLastThirtyDaysByLastUseAtMostTwentyAndShort(t *testing.T) {
	r := newRig(t, `{"headline":"shop is slow"}`)
	ctx := context.Background()
	if err := r.st.Save(ctx, r.incident(t, 40, rca("high", "")), Summary{CauseLabel: "an ancient cause"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if err := r.st.Save(ctx, r.incident(t, 1, rca("high", "")), Summary{CauseLabel: fmt.Sprintf("cause number %02d %s", i, strings.Repeat("x", 10))}); err != nil {
			t.Fatal(err)
		}
	}
	id := r.incident(t, 0, rca("high", ""))
	if err := r.s.Summarize(ctx, id); err != nil {
		t.Fatal(err)
	}
	block := r.fake.prompt[strings.Index(r.fake.prompt, "Known causes:"):]
	if strings.Contains(block, "ancient") || strings.Count(block, "\n") > 21 || len(block) > maxCauseChars+len("Known causes:\n") {
		t.Fatalf("%d lines, %d bytes", strings.Count(block, "\n"), len(block))
	}
}

func TestWhatIsKeptAndWhatIsNot(t *testing.T) {
	for _, tc := range []struct {
		name, out string
		headline  bool
		cause     string // "none", "offered", "new"
	}{
		{"an offered number", `{"headline":"orders-api is killed","cause":{"id":OFFERED}}`, true, "offered"},
		{"a number that was not offered", `{"headline":"orders-api is killed","cause":{"id":987654}}`, true, "none"},
		{"an offered label in other letters is that cause", `{"headline":"orders-api is killed","cause":{"label":" ORDERS-API memory LIMIT "}}`, true, "offered"},
		{"an invented name leaves the headline out", `{"headline":"payments-db is down","cause":{"id":OFFERED}}`, false, "offered"},
		{"an invented name leaves the new label out", `{"headline":"orders-api is killed","cause":{"label":"payments-db outage"}}`, true, "none"},
		{"a new grounded label", `{"headline":"orders-api is killed","cause":{"label":"node-b memory pressure"}}`, true, "new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, "")
			ctx := context.Background()
			offered := r.incident(t, 2, rca("high", ""))
			if err := r.st.Save(ctx, offered, Summary{CauseLabel: "orders-api memory limit"}); err != nil {
				t.Fatal(err)
			}
			_, oc := read(t, r.pool, offered)
			r.fake.out = strings.ReplaceAll(tc.out, "OFFERED", fmt.Sprint(*oc))
			id := r.incident(t, 0, rca("high", ""))
			if err := r.s.Summarize(ctx, id); err != nil {
				t.Fatal(err)
			}
			h, c := read(t, r.pool, id)
			if (h != nil) != tc.headline {
				t.Errorf("headline %v", h)
			}
			switch {
			case tc.cause == "none" && c != nil, tc.cause == "offered" && (c == nil || *c != *oc), tc.cause == "new" && (c == nil || *c == *oc):
				t.Errorf("cause %v (offered %d), want %s", c, *oc, tc.cause)
			}
		})
	}
}

func TestAnAnswerThatCannotBeUsedChangesNothingAndAnErrorIsReturned(t *testing.T) {
	r := newRig(t, "")
	ctx := context.Background()
	id := r.incident(t, 0, rca("high", ""))
	if err := r.st.Save(ctx, id, Summary{Headline: "kept"}); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{"I cannot say.", `{"headline":"payments-db is down"}`} {
		r.fake.out = out
		if err := r.s.Summarize(ctx, id); err == nil {
			t.Errorf("%q: no error", out)
		}
	}
	r.fake.err = errors.New("backend down")
	if err := r.s.Summarize(ctx, id); err == nil {
		t.Error("a backend error is lost")
	}
	if h, _ := read(t, r.pool, id); h == nil || *h != "kept" {
		t.Fatalf("headline %v", h)
	}
}

func TestALaterAnalysisOfTheSameRowReplacesBoth(t *testing.T) {
	r := newRig(t, `{"headline":"orders-api is killed","cause":{"label":"node-b memory pressure"}}`)
	ctx := context.Background()
	id := r.incident(t, 0, rca("high", ""))
	if err := r.s.Summarize(ctx, id); err != nil {
		t.Fatal(err)
	}
	r.fake.out = `{"headline":"node-b is full","cause":null}`
	if err := r.s.Summarize(ctx, id); err != nil {
		t.Fatal(err)
	}
	if h, c := read(t, r.pool, id); h == nil || *h != "node-b is full" || c != nil {
		t.Fatalf("headline %v cause %v", h, c)
	}
}

func TestCauseLinesStopAtTwentyOrAtTheCharacterLimit(t *testing.T) {
	var short, long []Cause
	for i := 0; i < 30; i++ {
		short = append(short, Cause{int64(i + 1), "cause"})
		long = append(long, Cause{int64(i + 1), strings.Repeat("y", 200)})
	}
	if n := strings.Count(causeLines(short), "\n"); n != maxCauses {
		t.Errorf("%d short lines", n)
	}
	if got := causeLines(long); len(got) > maxCauseChars || len(got) == 0 {
		t.Errorf("%d bytes", len(got))
	}
}

func TestThePromptAsksForCompoundWordsWithoutDashes(t *testing.T) {
	if !strings.Contains(instructions, "without dashes") {
		t.Error("the prompt does not ask for compound words without dashes")
	}
}

// slowLight blocks on the light route until its ctx ends, as a silent backend does; the heavy route answers.
type slowLight struct{ *fakeLLM }

func (s slowLight) Chat(ctx context.Context, m []wire.Message, t []wire.ToolDefinition, sys string) (llm.Response, error) {
	if rc := llm.RouteOf(ctx); rc != nil && rc.Route == llm.RouteLight {
		<-ctx.Done()
		return llm.Response{}, ctx.Err()
	}
	return s.fakeLLM.Chat(ctx, m, t, sys)
}

// The light lane gets the first part of the minute; when it ends on that limit, the heavy lane gets the rest.
func TestAHangingLightBackendFallsThroughToTheHeavyLane(t *testing.T) {
	old := lightFirst
	lightFirst = 50 * time.Millisecond
	defer func() { lightFirst = old }()
	pool := testPool(t)
	f := &fakeLLM{out: "{\"headline\":\"orders-api runs out of memory on node-b.\"}"}
	s := New(llm.Masking(slowLight{f}), nil, usage.New(pool), NewStore(pool))
	r := rig{pool, f, s, NewStore(pool)}
	id := r.incident(t, 0, rca("high", "Reached from 10.1.2.3."))
	if err := s.Summarize(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if h, _ := read(t, pool, id); h == nil {
		t.Error("no headline: the heavy lane was never reached")
	}
	if f.route != llm.RouteHeavy {
		t.Errorf("the answering call ran on %q", f.route)
	}
}
