package feedback

import (
	"context"
	"log/slog"
	"math"
	"strconv"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// One-click feedback on the resolve message. "RCA was right" stores the incident's OWN stored root
// cause as human-confirmed, because a person with standing clicked to say so: once per incident
// (trigger key below), a repeat is silent. "Something else" stores nothing and asks in the thread
// for the real cause, which then goes through `learn` or the check reaction. A wrong RCA is never
// written as a "confirmed negative": recall has no tier for it, and an empty row would read as a
// confirmation. The row exists only because a human clicked, and it records who.

const triggerKey = "button:rca-confirm"

// Host is what the flow needs from the app around it.
type Host interface {
	// MayUseAgent is SLACK_ALLOWED_USERS: the same standing as a mention.
	MayUseAgent(user string) bool
	// RootCauseOf is the incident's stored root cause ("" = none, or no such incident).
	RootCauseOf(ctx context.Context, id int64) (string, error)
	StoreFeedback(ctx context.Context, id int64, fb incidents.Feedback) (incidents.FeedbackResult, error)
}

// Click is a button press as the Slack app extracted it: Text is the message's first block's text
// (else its plain text), ThreadTS the message's thread (else ""), Value the button's value.
type Click struct {
	User, Channel, TS, ThreadTS, Text, Value string
	Confirmed                                bool // RCAConfirm, else RCACorrect
}

// Flow handles the two buttons.
type Flow struct {
	Host   Host
	Poster slackx.Poster
}

func verdictName(confirmed bool) string {
	if confirmed {
		return "confirmed"
	}
	return "corrected"
}

// Handle answers one click. Nothing is returned: every failure is told to the clicker or logged.
func (fl *Flow) Handle(ctx context.Context, c Click) {
	n, ok := jsstr.ToNumber(c.Value)
	if c.User == "" || c.Channel == "" || c.TS == "" || !ok || n != math.Trunc(n) || n <= 0 || n >= math.MaxInt64 {
		return
	}
	id, log, verdict := int64(n), logger.FromContext(ctx), verdictName(c.Confirmed)
	threadTs := c.ThreadTS
	if threadTs == "" {
		threadTs = c.TS
	}
	ephemeral := func(t string) {
		if err := fl.Poster.Ephemeral(ctx, slackx.Message{Channel: c.Channel, User: c.User, ThreadTS: threadTs, Text: t}); err != nil {
			log.Debug("[feedback] ephemeral failed", slog.Any("err", err))
		}
	}
	if !fl.Host.MayUseAgent(c.User) {
		log.Info("[feedback] click ignored — not in SLACK_ALLOWED_USERS", slog.String("verdict", verdict), slog.String("user", c.User))
		ephemeral("Only people allowed to use the agent can confirm an RCA.")
		return
	}
	if err := fl.act(ctx, c, id, threadTs, ephemeral); err != nil {
		log.Error("[feedback] click failed", slog.String("verdict", verdict), slog.Int64("incident", id), slog.Any("err", err))
	}
}

// act is the verdict itself. A nil return with the buttons left in place means it told the clicker why.
func (fl *Flow) act(ctx context.Context, c Click, id int64, threadTs string, ephemeral func(string)) error {
	log := logger.FromContext(ctx)
	if c.Confirmed {
		rc, err := fl.Host.RootCauseOf(ctx, id)
		if err != nil {
			return err
		}
		if rc == "" {
			ephemeral("Incident #" + strconv.FormatInt(id, 10) + " has no stored root cause to confirm — mention me with `learn` and say what it was.")
			return nil
		}
		outcome := "resolved"
		stored, err := fl.Host.StoreFeedback(ctx, id, incidents.Feedback{SlackUser: c.User, TriggerKey: triggerKey,
			RawExcerpt: "one-click confirmation on the resolve message", ConfirmedRootCause: &rc, Outcome: outcome})
		if err != nil || stored == incidents.FeedbackFailed {
			log.Warn("[feedback] confirmation not stored", slog.Int64("incident", id), slog.Any("err", err))
			ephemeral("Could not store the confirmation (the incident database did not answer) — try again, or use `learn`.")
			return nil
		}
		log.Info("[feedback] RCA confirmed", slog.Int64("incident", id), slog.String("user", c.User), slog.String("result", string(stored)))
	} else {
		_, err := fl.Poster.Post(ctx, slackx.Message{Channel: c.Channel, ThreadTS: threadTs, Text: "<@" + c.User +
			"> what was the real cause? Say it in this thread and mention me with `learn` (or react :white_check_mark: on the message that says it) — I'll remember that instead of my RCA."})
		if err != nil {
			return err
		}
		log.Info("[feedback] RCA disputed", slog.Int64("incident", id), slog.String("user", c.User))
	}
	if err := fl.Poster.Update(ctx, slackx.Message{Channel: c.Channel, TS: c.TS, Text: c.Text, Blocks: AnsweredBlocks(c.Text, c.Confirmed, c.User)}); err != nil {
		log.Warn("[feedback] could not update the resolve message", slog.String("ts", c.TS), slog.Any("err", err))
	}
	return nil
}
