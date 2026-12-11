package intake

import (
	"context"
	"log/slog"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

const (
	// ResumeFirstDelay is the first pass after start: cut investigations of the pod this one replaces
	// land a little AFTER this pod is up (a rollout drains the old pod once the new one is ready).
	ResumeFirstDelay = 5 * time.Second
	// ResumePoll is the poll: it is a poll, not a startup step, for the same reason.
	ResumePoll = 60 * time.Second
)

// Resumer picks up the alert investigations a shutdown cut short, on whichever pod claims them first.
// The DEL in ResumeQueue.Claim is the claim: two pods polling one cache run a job once, and past
// alerts.ResumeTTL (30 min) nothing is left to claim, so the thread's notice stands.
type Resumer struct {
	R     *Router
	Queue *alerts.ResumeQueue
	// Stopping reports a shutdown has begun: every pass from then on is skipped (nothing is claimed).
	// nil = never. It does not end Run: only Run's ctx does.
	Stopping func() bool
	// Timer is the clock: it fires once after d. nil = a real timer. Tests fire it by hand.
	Timer func(d time.Duration) (fired <-chan time.Time, stop func())
}

func (rs *Resumer) timer(d time.Duration) (<-chan time.Time, func()) {
	if rs.Timer != nil {
		return rs.Timer(d)
	}
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// Run polls until ctx ends: a pass after ResumeFirstDelay, then one every ResumePoll.
func (rs *Resumer) Run(ctx context.Context) {
	d := ResumeFirstDelay
	for {
		fired, stop := rs.timer(d)
		select {
		case <-ctx.Done():
			stop()
			return
		case <-fired:
		}
		rs.Once(ctx)
		d = ResumePoll
	}
}

// Once is one pass (TS resumeInterrupted). A group Alertmanager no longer has firing is closed with a
// line and its dedup claim released; firing, or unreadable (a lost RCA costs more than one more run),
// runs again in the same thread.
func (rs *Resumer) Once(ctx context.Context) {
	if rs.Stopping != nil && rs.Stopping() {
		return
	}
	r := rs.R
	for _, job := range rs.Queue.Claim(ctx) {
		name := labelName(job.Labels)
		state := r.alertmanagerState(ctx, job.Labels)
		post := func(text string) {
			if _, err := r.Poster.Post(ctx, slackx.Message{Channel: job.Channel, ThreadTS: job.ThreadTs, Text: text}); err != nil {
				slog.WarnContext(ctx, "[resume] could not post into thread", "thread", job.ThreadTs, "err", err)
			}
		}
		if state == alerts.StateCleared {
			r.Dedup.Clear(ctx, job.Labels)
			post("✅ *Resolved while I was restarting* — " + name + " is no longer firing, so the investigation I had to stop was not run again. Mention me if you still want it.")
			slog.InfoContext(ctx, "[resume] resolved during the restart — not re-run, dedup claim released", "alert", name, "thread", job.ThreadTs)
			continue
		}
		post("🔄 *Picking this investigation up again* — I restarted before it finished. Starting it over now; the RCA lands here.")
		slog.InfoContext(ctx, "[resume] investigating again", "alert", name, "thread", job.ThreadTs,
			"cutMinutesAgo", int(r.Now().Sub(time.UnixMilli(job.CutAt)).Minutes()+0.5), "alertmanager", state)
		r.Register(ctx, job)
		r.Investigator.Investigate(context.WithoutCancel(ctx), job)
	}
}
