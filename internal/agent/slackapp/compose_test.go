package slackapp

import (
	"context"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/intake"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// blockedAlert is the alert's model: it runs until its turn is cut.
type blockedAlert struct{ started chan struct{} }

func (b blockedAlert) Investigate(c context.Context, _, _ string, _ loop.InvestigateOptions) (string, error) {
	close(b.started)
	<-c.Done()
	return "", c.Err()
}

// noIncidents is the incident store's side of the alert run: nothing recalled, nothing stored.
type noIncidents struct{}

func (noIncidents) Store(context.Context, incidents.Incident) (int64, error) { return 0, nil }
func (noIncidents) RecallIncidents(context.Context, map[string]string, string) (string, error) {
	return "", nil
}
func (noIncidents) MarkRepeat(context.Context, int64, int64) error { return nil }
func (noIncidents) ResolvedRecently(context.Context, string, int, *incidents.Scope) ([]incidents.RecentResolved, error) {
	return nil, nil
}

// I3: the real intake router and the real Slack app on ONE slack.Shared, two slots. An alert runs in
// thread T and holds a slot; a mention in T waits for it although a slot is free (FIFO across the two
// packages); a mention in U takes the second slot; a mention in V finds none (one semaphore across
// both); the drain cuts all four, and each thread hears exactly one notice.
func TestAlertAndMentionsShareOneQueueOneSemaphoreAndOneDrain(t *testing.T) {
	fired := make(chan time.Time)
	g := newRig(t, func(d *Deps) {
		d.Sem = slack.NewSemaphore(2)
		d.Work.Timer = func(time.Duration) (<-chan time.Time, func()) { return fired, func() {} }
	})
	inv := blockedAlert{started: make(chan struct{})}
	wk := intake.NewWorker(intake.WorkerDeps{Runner: inv, Memory: g.mem, Incidents: noIncidents{}})
	r := intake.New(intake.Deps{Channel: "C1", Poster: g.slack, Dedup: alerts.NewDedup(nil), InFlight: alerts.NewInFlight(nil), Store: (*incidents.Store)(nil), Tools: struct{ mcpclient.Tools }{},
		Shared: g.app.Shared, Investigator: wk})
	wk.Attach(r)
	job := intake.Job{Channel: "C1", ThreadTs: "T.0", IssueText: "ALERT", Labels: map[string]string{"alertname": "A", "namespace": "n"},
		Running: alerts.InFlightEntry{Key: "A", Channel: "C1"}}
	r.Register(ctx, job)
	wk.Investigate(context.WithoutCancel(ctx), job)
	<-inv.started // the alert holds T and one slot

	reached := make(chan struct{}, 3)
	g.inv.err = context.Canceled // what a cut model call returns
	g.inv.do = func(c context.Context, _ loop.InvestigateOptions) { reached <- struct{}{}; <-c.Done() }
	mention := func(th string) {
		g.app.Mention(ctx, slackx.Mention{User: "U1", Channel: "C1", TS: th + ".5", ThreadTS: th + ".0", Text: "<@B> pods apa aja"})
	}
	nothingReaches := func(what string) { // a negative check: it can only fail on a real bug
		t.Helper()
		select {
		case <-reached:
			t.Fatal(what)
		case <-time.After(100 * time.Millisecond):
		}
	}
	mention("T")
	nothingReaches("the mention in T ran beside the alert in T: two queues")
	mention("U")
	<-reached // the second slot
	mention("V")
	nothingReaches("the mention in V found a third slot: two semaphores")

	res := make(chan []slack.Accepted)
	go func() { res <- g.work.Drain(40 * time.Second) }()
	fired <- time.Now()
	cut := <-res
	waitOrFailApp(t, r.Wait)
	waitOrFailApp(t, g.app.Wait)
	mentionOf := func(th string) slack.Accepted {
		return slack.Accepted{Channel: "C1", ThreadTs: th, Kind: slack.KindMention}
	}
	if len(cut) != 4 || cut[0].Kind != slack.KindAlert || cut[0].ThreadTs != "T.0" || cut[0].Resume == nil ||
		cut[1] != mentionOf("T.0") || cut[2] != mentionOf("U.0") || cut[3] != mentionOf("V.0") {
		t.Fatalf("cut %+v: the alert and the three mentions, in tracking order, from one drain", cut)
	}
	(&slack.CutNotifier{Poster: g.slack, Resume: alerts.NewResumeQueue(nil), InFlight: r.InFlight, Forget: r.Forget}).Notify(context.Background(), cut)
	heard := map[string][]string{}
	for _, p := range g.slack.Of(slackx.MethodPost) {
		if p.Text != ":pepe-hacker: On it..." {
			heard[p.ThreadTS] = append(heard[p.ThreadTS], p.Text)
		}
	}
	// T's alert has a job (kept for the next pod when the queue can: here it cannot, so the alert's own notice
	// stands, which also tells the mention behind it to ask again); U and V had only a mention.
	for th, notice := range map[string]string{"T.0": slack.RestartNotice[slack.KindAlert], "U.0": slack.RestartNotice[slack.KindMention], "V.0": slack.RestartNotice[slack.KindMention]} {
		if got := heard[th]; len(got) != 1 || got[0] != notice {
			t.Errorf("thread %s heard %q: exactly one notice, no error line", th, got)
		}
	}
	for range 2 {
		slot, cancel := context.WithTimeout(ctx, 5*time.Second)
		release, err := g.app.Acquire(slot)
		cancel()
		if err != nil {
			t.Fatal("a slot was not given back")
		}
		defer release()
	}
}

func waitOrFailApp(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a turn was not cut by the drain")
	}
}
