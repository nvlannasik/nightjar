package trace

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

type memSink struct {
	mu    sync.Mutex
	rows  []Row
	calls int
	err   error
}

func (m *memSink) Insert(_ context.Context, rows []Row) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.err != nil {
		return m.err
	}
	m.rows = append(m.rows, rows...)
	return nil
}

func rec() (*memSink, *Recorder) {
	s := &memSink{}
	return s, New(s, "prod", "abc")
}

func gates(rows []Row) []string {
	var out []string
	for _, r := range rows {
		if r.Kind == "gate" {
			out = append(out, *r.Name+":"+*r.Outcome)
		}
	}
	return out
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestRunIsBufferedAndWrittenOnceInOrder(t *testing.T) {
	s, r := rec()
	ctx := context.Background()
	r.Start("1.1", map[string]any{"issue": "x"})
	r.Tool("1.1", "k8s_list_pods", map[string]any{"namespace": "a"}, "[]", nil, 5)
	r.Gate(ctx, "1.1", "placeholder", "refused", "X", nil)
	r.End("1.1", map[string]any{"answer": "done"})
	if len(s.rows) != 0 {
		t.Fatal("written before Finish")
	}
	r.Finish(ctx, "1.1")
	r.Finish(ctx, "1.1") // twice: still one write
	if s.calls != 1 || len(s.rows) != 4 {
		t.Fatalf("calls %d rows %d", s.calls, len(s.rows))
	}
	for i, k := range []string{"start", "tool", "gate", "end"} {
		if s.rows[i].Seq != i || s.rows[i].Kind != k {
			t.Fatalf("row %d: %+v", i, s.rows[i])
		}
	}
	run, _ := s.rows[0].Payload["run"].(string)
	for _, row := range s.rows {
		if run == "" || row.Payload["run"] != run {
			t.Fatalf("run id: %v", row.Payload)
		}
	}
	if s.rows[0].Payload["source"] != "prod" || s.rows[0].Payload["sha"] != "abc" || s.rows[2].Payload["source"] != "prod" {
		t.Fatalf("source/sha: %v %v", s.rows[0].Payload, s.rows[2].Payload)
	}
}

func TestNudgeResolution(t *testing.T) {
	ctx := context.Background()
	s, r := rec()
	r.Start("1.1", nil)
	r.Gate(ctx, "1.1", "log-gap", "nudge", "", nil)
	r.End("1.1", nil)
	r.Finish(ctx, "1.1")
	eq(t, gates(s.rows), []string{"log-gap:nudge", "log-gap:accepted"})

	s, r = rec()
	r.Start("2.2", nil)
	r.Gate(ctx, "2.2", "log-gap", "nudge", "", nil)
	r.ResolveNudge("2.2", NudgeKeptEarlier)
	r.End("2.2", nil)
	r.Finish(ctx, "2.2")
	eq(t, gates(s.rows), []string{"log-gap:nudge", "log-gap:kept-earlier"})
}

func TestSecondNudgeResolvesFirstAsAccepted(t *testing.T) {
	ctx := context.Background()
	s, r := rec()
	r.Start("1.1", nil)
	r.Gate(ctx, "1.1", "log-gap", "nudge", "", nil)
	r.Gate(ctx, "1.1", "image-gap", "nudge", "", nil)
	r.ResolveNudge("1.1", NudgeRestored)
	r.Finish(ctx, "1.1")
	eq(t, gates(s.rows), []string{"log-gap:nudge", "log-gap:accepted", "image-gap:nudge", "image-gap:restored"})
}

func TestGateWithoutRunIsWrittenOnItsOwn(t *testing.T) {
	s, r := rec()
	r.Gate(context.Background(), "9.9", "rca-structure", "card", "", nil)
	r.Drain()
	if len(s.rows) != 1 || s.rows[0].Seq != 0 {
		t.Fatalf("%+v", s.rows)
	}
	if v, ok := s.rows[0].Payload["run"]; !ok || v != nil {
		t.Fatalf("run must be an explicit null: %v", s.rows[0].Payload)
	}
	if s.rows[0].Payload["source"] != "prod" {
		t.Fatal("source")
	}
}

func TestLLMAndToolOutsideRunIgnored(t *testing.T) {
	s, r := rec()
	r.Tool("9.9", "x", nil, "y", nil, 1)
	r.Finish(context.Background(), "9.9")
	if len(s.rows) != 0 || s.calls != 0 {
		t.Fatal("recorded")
	}
}

func TestHugeResultCappedInUTF16AndFlagged(t *testing.T) {
	s, r := rec()
	r.Start("1.1", nil)
	r.Tool("1.1", "loki", nil, "a\x00b\xff"+strings.Repeat("😀", MaxResultChars), nil, 1)
	r.Finish(context.Background(), "1.1")
	p := s.rows[1].Payload
	res, _ := p["result"].(string)
	if p["truncated"] != true || jsstr.Len16(res) > MaxResultChars || strings.ContainsRune(res, 0) || !strings.HasPrefix(res, "ab�😀") {
		t.Fatalf("truncated=%v len16=%d prefix=%q", p["truncated"], jsstr.Len16(res), res[:12])
	}
}

func TestToolErrorShape(t *testing.T) {
	s, r := rec()
	r.Start("1.1", nil)
	r.Tool("1.1", "bad", map[string]any{"a": 1}, "", errors.New("boom"), 3)
	r.Finish(context.Background(), "1.1")
	p := s.rows[1].Payload
	if p["error"] != "boom" || p["ms"] != int64(3) {
		t.Fatalf("%v", p)
	}
	if _, has := p["result"]; has {
		t.Fatal("error rows carry no result")
	}
}

func TestGateDetailCapped(t *testing.T) {
	s, r := rec()
	r.Start("1.1", nil)
	r.Gate(context.Background(), "1.1", "log-gap", "refused", strings.Repeat("x", 900), map[string]any{"k": "v"})
	r.Finish(context.Background(), "1.1")
	p := s.rows[1].Payload
	if d, _ := p["detail"].(string); len(d) != 500 || p["k"] != "v" {
		t.Fatalf("%v", p)
	}
}

func TestNilSinkIsDisabledAndNeverPanics(t *testing.T) {
	r := New(nil, "prod", "x")
	if r.Enabled() {
		t.Fatal("enabled")
	}
	r.Start("1.1", nil)
	r.Gate(context.Background(), "1.1", "log-gap", "nudge", "", nil)
	r.Finish(context.Background(), "1.1")
}

func TestFailingSinkCostsTheTraceOnly(t *testing.T) {
	s := &memSink{err: errors.New("db down")}
	r := New(s, "prod", "x")
	r.Start("1.1", nil)
	r.Finish(context.Background(), "1.1") // must return, not panic
	if s.calls != 1 {
		t.Fatalf("calls %d", s.calls)
	}
}

func TestStartFlushesAnUnfinishedRun(t *testing.T) {
	s, r := rec()
	r.Start("1.1", nil)
	r.Start("1.1", nil)
	r.Finish(context.Background(), "1.1")
	r.Drain()
	if len(s.rows) != 2 || s.rows[0].Payload["run"] == s.rows[1].Payload["run"] {
		t.Fatalf("two runs, two ids: %+v", s.rows)
	}
}

func TestOpenRunsAreBounded(t *testing.T) {
	s, r := rec()
	for i := 0; i < MaxOpenRuns+1; i++ {
		r.Start(fmt.Sprint(i), nil)
	}
	r.Drain()
	if len(s.rows) != 1 || s.rows[0].ThreadTs != "0" {
		t.Fatalf("oldest not flushed: %+v", s.rows)
	}
}

func TestRecorderConcurrentThreads(t *testing.T) {
	s, r := rec()
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		th := fmt.Sprintf("1.1/sub-%d", i)
		r.Start(th, nil)
		for j := 0; j < 4; j++ { // several goroutines on ONE thread too
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := 0; k < 25; k++ {
					r.Tool(th, "t", nil, "ok", nil, 1)
					r.Gate(ctx, th, "repeat-call", "refused", "", nil)
				}
			}()
		}
	}
	wg.Wait()
	for i := 0; i < 20; i++ {
		r.Finish(ctx, fmt.Sprintf("1.1/sub-%d", i))
	}
	seen := map[string]int{}
	for _, row := range s.rows {
		if row.Seq != seen[row.ThreadTs] {
			t.Fatalf("%s seq %d want %d", row.ThreadTs, row.Seq, seen[row.ThreadTs])
		}
		seen[row.ThreadTs]++
	}
	if len(seen) != 20 || len(s.rows) != 20*(1+4*25*2) {
		t.Fatalf("threads %d rows %d", len(seen), len(s.rows))
	}
}

type blockSink struct {
	memSink
	gate chan struct{}
}

func (b *blockSink) Insert(ctx context.Context, rows []Row) error {
	<-b.gate
	return b.memSink.Insert(ctx, rows)
}

func TestStartDoesNotWaitOnTheDatabase(t *testing.T) {
	b := &blockSink{gate: make(chan struct{})}
	r := New(b, "prod", "x")
	r.Start("1.1", nil)
	done := make(chan struct{})
	go func() { r.Start("1.1", nil); close(done) }() // flushes the first run
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Start blocked on the sink")
	}
	close(b.gate)
	r.Drain()
	if len(b.rows) != 1 {
		t.Fatalf("flushed rows %d", len(b.rows))
	}
}

func TestConcurrentStartsLoseNoRun(t *testing.T) {
	s, r := rec()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r.Start("1.1", nil) }()
	}
	wg.Wait()
	r.Finish(context.Background(), "1.1")
	r.Drain()
	ids := map[any]bool{}
	for _, row := range s.rows {
		ids[row.Payload["run"]] = true
	}
	if len(s.rows) != 50 || len(ids) != 50 {
		t.Fatalf("rows %d runs %d, want 50", len(s.rows), len(ids))
	}
}

func TestGateRacingFinishIsNeverLost(t *testing.T) {
	ctx := context.Background()
	for i := 0; i < 200; i++ {
		s, r := rec()
		r.Start("1.1", nil)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); r.Gate(ctx, "1.1", "log-gap", "refused", "", nil) }()
		go func() { defer wg.Done(); r.Finish(ctx, "1.1") }()
		wg.Wait()
		r.Drain()
		if got := gates(s.rows); len(got) != 1 {
			t.Fatalf("iteration %d: gate rows %v", i, got)
		}
	}
}

func TestEvictionTakesTheOldestRun(t *testing.T) {
	s, r := rec()
	for i := 0; i < MaxOpenRuns; i++ {
		r.Start(fmt.Sprint(i), nil)
	}
	r.Start("5", nil) // restart a middle run: it flushes itself, not the oldest
	r.Drain()
	if len(s.rows) != 1 || s.rows[0].ThreadTs != "5" {
		t.Fatalf("%+v", s.rows)
	}
	r.Start("new", nil) // now full again: the oldest open run ("0") goes
	r.Drain()
	if len(s.rows) != 2 || s.rows[1].ThreadTs != "0" {
		t.Fatalf("%+v", s.rows)
	}
}

func TestNilRecorderIsNoOp(t *testing.T) {
	var r *Recorder
	r.Start("1", nil)
	r.Skills("1", nil)
	r.ResolveNudge("1", NudgeAccepted)
	r.Finish(context.Background(), "1")
	r.Drain()
}

func TestGateAfterFinishIsWrittenInTheBackground(t *testing.T) {
	b := &blockSink{gate: make(chan struct{})}
	r := New(b, "prod", "x")
	done := make(chan struct{})
	go func() { r.Gate(context.Background(), "1.1", "grounding", "nudge", "", nil); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a post-Finish Gate waited on the sink")
	}
	drained := make(chan struct{})
	go func() { r.Drain(); close(drained) }()
	select {
	case <-drained:
		t.Fatal("Drain did not wait for the gate write")
	case <-time.After(50 * time.Millisecond):
	}
	close(b.gate)
	<-drained
	if len(b.rows) != 1 {
		t.Fatalf("rows %d", len(b.rows))
	}
}
