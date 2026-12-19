package approval

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

const (
	defaultPoll = 30 * time.Second
	// tickTimeout bounds one pass: a verdict claimed from Postgres must still be posted when shutdown begins.
	tickTimeout = 2 * time.Minute
)

// Poll runs a pass every PollEvery until ctx ends (TS startVerificationPoller); AfterTick, when set, ends each
// pass under the same bound. The schedule is in Postgres, not here: it only asks "is anything due", so a check
// outlives the pod that scheduled it. The timer is re-armed AFTER the work, so one slow pass cannot overlap the
// next. A pass in progress when ctx ends finishes.
func (f *Flow) Poll(ctx context.Context) {
	every := f.PollEvery
	if every <= 0 {
		every = defaultPoll
	}
	slog.InfoContext(ctx, fmt.Sprintf("[remediation] verification poller every %ds", int(every.Round(time.Second).Seconds()))) // TS's line
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tickTimeout)
		if err := slack.Guard(tctx, "remediation poll", func() error { f.Tick(tctx); return nil }); err != nil {
			slog.ErrorContext(tctx, "[remediation] verification poll failed", "err", err)
		}
		if f.AfterTick != nil { // its own guard: a failed verdict post must not stop the rest of the pass
			_ = slack.Guard(tctx, "poll tick", func() error { f.AfterTick(tctx); return nil })
		}
		cancel()
	}
}

// Tick is one pass: post each due verdict into its own thread (and tell the agent, so it knows its own fix did
// not hold before the next follow-up), then close the cards whose approval window passed. The two halves are
// independent: one failing post must not stop the rest.
func (f *Flow) Tick(ctx context.Context) {
	t := f.Remediation.RunDueChecks(ctx)
	for _, p := range t.Posts {
		if err := f.say(ctx, p.Channel, p.ThreadTS, p.Text); err != nil {
			slog.ErrorContext(ctx, "[remediation] could not post a verdict", "thread", p.ThreadTS, "err", err)
			continue
		}
		f.note(ctx, p.ThreadTS, remediation.VerificationNote(p.Text))
	}
	for _, c := range t.Expired {
		slog.InfoContext(ctx, "[remediation] expired card — the approval window passed without a click", "id", c.ID)
		// The agent is told too, for the same reason a refusal is: the loop never sees a lifecycle event.
		f.note(ctx, c.ThreadTS, remediation.ExpiredNote(c))
		if c.Channel == "" || c.TS == "" {
			continue
		}
		text := remediation.ExpiredLine(c)
		if err := f.Poster.Update(ctx, slackx.Message{Channel: c.Channel, TS: c.TS, Text: text, Blocks: blocks.RemediationStatus(text)}); err != nil {
			slog.ErrorContext(ctx, "[remediation] could not close the card in Slack", "id", c.ID, "err", err)
		}
	}
	for _, w := range t.Swept {
		f.swept(ctx, w)
	}
}

// swept closes one stuck execution: the thread hears it once, the card stops offering anything.
func (f *Flow) swept(ctx context.Context, w remediation.Swept) {
	slog.WarnContext(ctx, "[remediation] stuck execution closed as outcome unknown", "id", w.ID, "cluster", w.Cluster)
	f.note(ctx, w.ThreadTS, remediation.SweptNote(w))
	text := remediation.SweptLine(w)
	if w.Channel != "" && w.ThreadTS != "" {
		if err := f.say(ctx, w.Channel, w.ThreadTS, text); err != nil {
			slog.ErrorContext(ctx, "[remediation] could not post a stuck-execution note", "id", w.ID, "err", err)
		}
	}
	if w.Channel == "" || w.TS == "" {
		return
	}
	if err := f.Poster.Update(ctx, slackx.Message{Channel: w.Channel, TS: w.TS, Text: text, Blocks: blocks.RemediationStatus(text)}); err != nil {
		slog.ErrorContext(ctx, "[remediation] could not close the card in Slack", "id", w.ID, "err", err)
	}
}
