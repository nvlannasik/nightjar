package slack

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/pkg/cache"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// firedTimer is a budget clock the test fires by hand; armed says Drain is waiting on it.
func firedTimer() (timer func(time.Duration) (<-chan time.Time, func()), armed chan struct{}, fire func()) {
	ch := make(chan time.Time)
	armed = make(chan struct{}, 1)
	timer = func(time.Duration) (<-chan time.Time, func()) { armed <- struct{}{}; return ch, func() {} }
	return timer, armed, func() { close(ch) }
}

func TestDrainNothingInFlight(t *testing.T) {
	noLeak(t)
	w := NewInFlightWork[string]()
	timer, _, _ := firedTimer()
	w.Timer = timer
	if cut := w.Drain(time.Hour); len(cut) != 0 {
		t.Fatal(cut)
	}
}

func TestDrainReportsOnlyWhatIsStillRunning(t *testing.T) {
	noLeak(t)
	w := NewInFlightWork[string]()
	timer, armed, fire := firedTimer()
	w.Timer = timer
	w.Track("stuck")
	w.Track("fast")()
	res := make(chan []string, 1)
	go func() { res <- w.Drain(time.Hour) }()
	<-armed
	fire()
	if cut := <-res; len(cut) != 1 || cut[0] != "stuck" {
		t.Fatal(cut)
	}
}

func TestDrainReturnsWhenEverythingSettles(t *testing.T) {
	noLeak(t)
	w := NewInFlightWork[string]()
	timer, armed, _ := firedTimer() // never fired: only settling can end it
	w.Timer = timer
	a, b := w.Track("a"), w.Track("b")
	res := make(chan []string, 1)
	go func() { res <- w.Drain(time.Hour) }()
	<-armed
	a()
	b()
	if cut := <-res; len(cut) != 0 {
		t.Fatal(cut)
	}
}

// A turn finishing as the budget expires is finished or cut, exactly one; a late done is inert.
func TestDrainBoundaryReportsOnce(t *testing.T) {
	noLeak(t)
	for range 300 {
		w := NewInFlightWork[string]()
		ch := make(chan time.Time)
		close(ch) // the budget is already over
		w.Timer = func(time.Duration) (<-chan time.Time, func()) { return ch, func() {} }
		done := w.Track("x")
		fin := make(chan struct{})
		go func() { done(); close(fin) }()
		cut := w.Drain(time.Hour)
		<-fin
		done() // idempotent
		if len(cut) > 1 {
			t.Fatal("reported twice", cut)
		}
		if again := w.Drain(time.Hour); len(again) != 0 {
			t.Fatal("reported again", again)
		}
	}
}

func TestNoticeTextsAreTS(t *testing.T) {
	if RestartNotice[KindMention] != "⚠️ I restarted before I could answer this, so nothing was posted for it. Mention me again to re-run it." ||
		RestartNotice[KindAlert] != "⚠️ I restarted before this investigation finished, so no RCA was posted. Mention me in this thread to investigate it again." ||
		ResumeNotice != "⚠️ I restarted before this investigation finished. I will pick it up again in this thread once I am back (within 30 minutes) if the alert is still firing — after that, mention me to investigate it again." {
		t.Fatal("notice text drifted from TS")
	}
}

// Review Focus 3: a shutdown during an investigation. The drain cuts the turn at the END of the
// budget, and exactly one notice or resume job follows, with no error message.
func TestDrainCutsTurnOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kind    string
		resume  bool // the alert carries a job
		noCache bool // the queue cannot keep it: Save returns false
		want    string
		jobs    int
	}{
		{"alert with a job", KindAlert, true, false, ResumeNotice, 1},
		{"alert whose job cannot be kept", KindAlert, true, true, RestartNotice[KindAlert], 0},
		{"mention", KindMention, false, false, RestartNotice[KindMention], 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noLeak(t)
			c, _, clk := newEnv(t)
			q := NewThreadQueue(NewLock(c, clk.opts(Options{Lease: time.Hour})))
			w := NewInFlightWork[Accepted]()
			timer, armed, fire := firedTimer()
			w.Timer = timer
			acc := Accepted{Channel: "C1", ThreadTs: "222.2", Kind: tc.kind}
			if tc.resume {
				acc.Resume = &alerts.ResumeJob{Channel: "C1", ThreadTs: "222.2", IssueText: "alert", Running: alerts.InFlightEntry{Key: "k"}}
			}
			inflight := alerts.NewInFlight(c)
			inflight.Publish(ctx, "222.2", alerts.InFlightEntry{Key: "k"})

			slackFake := &slackx.Fake{}
			tctx := w.Ctx()
			started, turnErr, ctxAtStart := make(chan struct{}), make(chan error, 1), make(chan error, 1)
			go func() {
				done := w.Track(acc)
				defer done()
				err := q.Run(tctx, "222.2", func(c context.Context) error {
					ctxAtStart <- c.Err()
					close(started)
					<-c.Done() // runs until the budget ends
					return c.Err()
				})
				if err != nil && !TurnCut(tctx, err) { // a real handler's user-facing error
					_, _ = slackFake.Post(ctx, slackx.Message{Channel: "C1", ThreadTS: "222.2", Text: "error: " + err.Error()})
				}
				turnErr <- err
			}()
			<-started
			cut := make(chan []Accepted, 1)
			go func() { cut <- w.Drain(40 * time.Second) }()
			<-armed
			if err := w.Ctx().Err(); err != nil {
				t.Fatal("turn ctx cancelled at the start of the drain", err)
			}
			if err := <-ctxAtStart; err != nil {
				t.Fatal(err)
			}
			fire()
			got := <-cut
			if err := <-turnErr; err != context.Canceled {
				t.Fatalf("turn must come back with ctx.Err(), got %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("cut %v", got)
			}
			rq := alerts.NewResumeQueue(c)
			n := &CutNotifier{Poster: slackFake, Resume: rq, InFlight: inflight}
			var forgot []string
			n.Forget = func(ts string) { forgot = append(forgot, ts) }
			n.Now = func() time.Time { return time.UnixMilli(1_700_000_000_000) }
			if tc.noCache {
				n.Resume = alerts.NewResumeQueue(nil) // nothing can be kept
			}
			n.Notify(ctx, got)
			if tc.kind == KindAlert && (len(forgot) != 1 || forgot[0] != "222.2") {
				t.Fatalf("forget %v", forgot)
			}
			posts := slackFake.Of(slackx.MethodPost)
			if len(posts) != 1 || posts[0].Text != tc.want || posts[0].ThreadTS != "222.2" {
				t.Fatalf("posts %+v", posts)
			}
			jobs := rq.Claim(ctx)
			if len(jobs) != tc.jobs {
				t.Fatalf("resume jobs %d, want %d", len(jobs), tc.jobs)
			}
			if tc.jobs == 1 && jobs[0].CutAt != 1_700_000_000_000 {
				t.Fatalf("cutAt %d", jobs[0].CutAt)
			}
			if tc.jobs == 1 && posts[0].Text != ResumeNotice { // never a notice that denies the kept job
				t.Fatal("job kept but thread told otherwise")
			}
			if len(inflight.Remote(ctx)) != 0 && tc.kind == KindAlert {
				t.Fatal("in-flight entry left behind")
			}
			if again := w.Drain(time.Hour); len(again) != 0 {
				t.Fatal("cut work reported twice")
			}
		})
	}
}

func TestTurnCut(t *testing.T) {
	live := context.Background()
	cancelled, cancel := context.WithCancel(live)
	cancel()
	deadline, cancel2 := context.WithDeadline(live, time.Unix(0, 0))
	defer cancel2()
	boom := errors.New("boom")
	for _, tc := range []struct {
		name string
		c    context.Context
		err  error
		want bool
	}{
		{"cut: ctx done and its error", cancelled, context.Canceled, true},
		{"cut: wrapped", cancelled, fmt.Errorf("llm: %w", context.Canceled), true},
		{"cut: deadline", deadline, context.DeadlineExceeded, true},
		{"ordinary error, ctx live", live, boom, false},
		{"cancellation error but ctx live (an inner timeout)", live, context.Canceled, false},
		{"ordinary error after the cut", cancelled, boom, true},
		{"no error", cancelled, nil, false},
	} {
		if got := TurnCut(tc.c, tc.err); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func notifier(c cache.Client) (*CutNotifier, *slackx.Fake) {
	f := &slackx.Fake{}
	return &CutNotifier{Poster: f, Resume: alerts.NewResumeQueue(c), InFlight: alerts.NewInFlight(c)}, f
}

// Two turns in one thread plus one in another: two posts.
func TestEveryThreadToldOnce(t *testing.T) {
	n, f := notifier(nil)
	n.Notify(ctx, []Accepted{
		{Channel: "C1", ThreadTs: "111.1", Kind: KindMention},
		{Channel: "C1", ThreadTs: "111.1", Kind: KindMention},
		{Channel: "C1", ThreadTs: "222.2", Kind: KindAlert},
	})
	posts := f.Of(slackx.MethodPost)
	if len(posts) != 2 {
		t.Fatalf("posts %+v", posts)
	}
	for _, p := range posts {
		want := RestartNotice[KindMention]
		if p.ThreadTS == "222.2" {
			want = RestartNotice[KindAlert]
		}
		if p.Text != want {
			t.Fatalf("%s: %q", p.ThreadTS, p.Text)
		}
	}
}

func TestDrainCutsInTrackingOrder(t *testing.T) {
	noLeak(t)
	w := NewInFlightWork[int]()
	ch := make(chan time.Time)
	close(ch)
	w.Timer = func(time.Duration) (<-chan time.Time, func()) { return ch, func() {} }
	for i := range 20 {
		w.Track(i)
	}
	cut := w.Drain(time.Hour)
	if len(cut) != 20 {
		t.Fatalf("cut %d of 20", len(cut))
	}
	for i, v := range cut {
		if v != i {
			t.Fatalf("cut out of order at %d: %d", i, v)
		}
	}
}

func TestZeroSizeMetaDoesNotCollide(t *testing.T) {
	noLeak(t)
	w := NewInFlightWork[struct{}]()
	ch := make(chan time.Time)
	close(ch)
	w.Timer = func(time.Duration) (<-chan time.Time, func()) { return ch, func() {} }
	w.Track(struct{}{})
	w.Track(struct{}{})
	if cut := w.Drain(time.Hour); len(cut) != 2 {
		t.Fatal(len(cut))
	}
}

// An alert turn with a mention (or a question of the dashboard) queued behind it in the same thread: the alert's
// job is kept whichever was tracked last, and the thread gets the one resume notice, with one more sentence for
// whoever waited. (Until Task 3b the last tracked won the notice, and a mention after the alert lost the job.)
func TestNotifyKeepsAnAlertsJobWhenSomebodyWaitsBehindIt(t *testing.T) {
	waited := ResumeNotice + " Whoever asked something here in the meantime: mention me again."
	job := alerts.ResumeJob{Channel: "C1", ThreadTs: "1.1"}
	for name, cut := range map[string][]Accepted{
		"the mention last":  {{Channel: "C1", ThreadTs: "1.1", Kind: KindAlert, Resume: &job}, {Channel: "C1", ThreadTs: "1.1", Kind: KindMention}},
		"the mention first": {{Channel: "C1", ThreadTs: "1.1", Kind: KindMention}, {Channel: "C1", ThreadTs: "1.1", Kind: KindAlert, Resume: &job}},
	} {
		c, _, _ := newEnv(t)
		n, f := notifier(c)
		n.Notify(ctx, cut)
		if p := f.Of(slackx.MethodPost); len(p) != 1 || p[0].Text != waited {
			t.Fatalf("%s: %+v", name, p)
		}
		if jobs := n.Resume.Claim(ctx); len(jobs) != 1 || jobs[0].ThreadTs != "1.1" {
			t.Errorf("%s: the alert's job was not kept: %+v", name, jobs)
		}
	}
	// nobody waited: the notice is as it was; a mention alone says what it said
	c, _, _ := newEnv(t)
	n, f := notifier(c)
	n.Notify(ctx, []Accepted{{Channel: "C1", ThreadTs: "1.1", Kind: KindAlert, Resume: &job}, {Channel: "C1", ThreadTs: "2.2", Kind: KindMention}})
	said := map[string]string{} // threads are told at the same time: no order is promised
	for _, p := range f.Of(slackx.MethodPost) {
		said[p.ThreadTS] = p.Text
	}
	if len(said) != 2 || said["1.1"] != ResumeNotice || said["2.2"] != RestartNotice[KindMention] {
		t.Fatalf("%+v", said)
	}
}

// Work the agent started itself (a merged alert's follow-up, an automatic postmortem) is no waiting person: no
// "whoever asked" sentence, no "mention me again" for work nobody mentioned, and a person's cut turn is the one told.
func TestNotifyOwnWorkIsNotAPersonWaiting(t *testing.T) {
	job := alerts.ResumeJob{Channel: "C1", ThreadTs: "1.1"}
	c, _, _ := newEnv(t)
	n, f := notifier(c)
	n.Notify(ctx, []Accepted{
		{Channel: "C1", ThreadTs: "1.1", Kind: KindAlert, Resume: &job},
		{Channel: "C1", ThreadTs: "1.1", Kind: KindMention, Own: true},
		{Channel: "C1", ThreadTs: "2.2", Kind: KindMention, Own: true},
		{Channel: "C1", ThreadTs: "3.3", Kind: KindMention},
		{Channel: "C1", ThreadTs: "3.3", Kind: KindMention, Own: true},
	})
	said := map[string]string{}
	for _, p := range f.Of(slackx.MethodPost) {
		said[p.ThreadTS] = p.Text
	}
	if len(said) != 3 || said["1.1"] != ResumeNotice || said["2.2"] != OwnRestartNotice || said["3.3"] != RestartNotice[KindMention] {
		t.Fatalf("%+v", said)
	}
	if strings.Contains(OwnRestartNotice, "Mention me") {
		t.Error("nobody mentioned it")
	}
}
