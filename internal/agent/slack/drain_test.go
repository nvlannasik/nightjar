package slack

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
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
		!strings.HasSuffix(ResumeNotice, "mention me to investigate it again.") {
		t.Fatal("notice text drifted from TS")
	}
}

// Review Focus 3: a shutdown during an investigation. The drain cuts the turn at the END of the
// budget, and exactly one notice or resume job follows, with no error message.
func TestDrainCutsTurnOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   string
		resume bool
		want   string
		jobs   int
	}{
		{"alert with a job", KindAlert, true, ResumeNotice, 1},
		{"alert without Valkey job", KindAlert, false, RestartNotice[KindAlert], 0},
		{"mention", KindMention, false, RestartNotice[KindMention], 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noLeak(t)
			c, _, clk := newEnv(t)
			q := NewThreadQueue(NewLock(c, clk.opts(Options{Lease: time.Hour})), NewSemaphore(2))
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
			started, turnErr, ctxAtStart := make(chan struct{}), make(chan error, 1), make(chan error, 1)
			go func() {
				done := w.Track(acc)
				defer done()
				turnErr <- q.Run(w.Ctx(), "222.2", func(c context.Context) error {
					ctxAtStart <- c.Err()
					close(started)
					<-c.Done() // runs until the budget ends
					return c.Err()
				})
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
			if tc.kind == KindAlert && !tc.resume {
				n.Resume = alerts.NewResumeQueue(nil) // nothing can be kept
			}
			n.Notify(ctx, got)
			posts := slackFake.Of(slackx.MethodPost)
			if len(posts) != 1 || posts[0].Text != tc.want || posts[0].ThreadTS != "222.2" {
				t.Fatalf("posts %+v", posts)
			}
			if jobs := rq.Claim(ctx); len(jobs) != tc.jobs {
				t.Fatalf("resume jobs %d, want %d", len(jobs), tc.jobs)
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
