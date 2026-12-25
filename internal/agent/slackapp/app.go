package slackapp

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/digest"
	"github.com/nvlannasik/nightjar/internal/agent/feedback"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/people"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Deps is everything the app reads. Poster, Reader, Shared.Queue, Inv, Replies, Mem, Incidents,
// Postmortems and Drafter are required (New panics without one). Every other interface may be nil: the
// feature behind it is then off (no VM agents, no tours, no learn).
type Deps struct {
	// Shared is the one intake.Router holds too (see slack.Shared for its nil rule): the thread queue,
	// the semaphore a mention turn takes a slot of INSIDE its turn (as TS mention.ts does), and the
	// drain's in-flight work, on whose ctx the handlers and turns run.
	slack.Shared

	Poster slackx.Poster
	Reader slackx.Reader
	Reg    cluster.Registry

	// SLACK_ALLOWED_USERS, SLACK_ONCALL_USERS, SLACK_APPROVER_USERS and SLACK_LEARN_REACTION.
	Allowed, Oncall, Approvers []string
	LearnReaction              string // "" = white_check_mark
	DashboardURL               string // DASHBOARD_PUBLIC_URL, for a postmortem's link

	MentionToolRounds, TourToolRounds int

	Inv         Investigator
	Replies     Replier
	Mem         Memory
	Incidents   Incidents
	Statuses    Statuses
	Dedup       DedupClearer
	Learner     Learner
	Postmortems Postmortems
	Drafter     Drafter
	VMs         VMStore
	Tours       *Tours
	Proposer    Proposer
	Digest      digest.Builder
	// OnAction receives every button press the app does not own (3e's approve/reject); true = handled.
	OnAction func(ctx context.Context, a slackx.Action) bool
	Now      func() time.Time
	// Stopping is true from the first step of the shutdown, long before the drain ends: nothing new may be
	// asked from the dashboard then (nil = never).
	Stopping func() bool
}

// App is the Slack app. It is the slackx.Handler of Client.Run. Build with New.
//
// Its handlers run on the drain's ctx (TurnCtx), never on the one Run hands them: SIGTERM cancels Run's
// ctx first, and a status command's claim release, a learn, a feedback click or a digest caught on it
// would fail silently (their error post rides the same dead ctx). So 3f must not wait for Run to return
// before it drains: Run waits for its handlers, and they end with the drain at the latest. Cancel Run's
// ctx, then follow intake.Router's shutdown order, then collect Run's return.
type App struct {
	Deps
	bg sync.WaitGroup

	mu       sync.Mutex
	tourSeen map[string]bool // threads that had a tour: there a follow-up naming a namespace is a tour too

	ask askState // the limits of what is asked from the dashboard (ask.go)
}

var _ slackx.Handler = (*App)(nil)

// New returns an App; it starts nothing. It panics without a required dependency: a wiring fault fails
// the start, never the first mention.
func New(d Deps) *App {
	d.Require("slackapp")
	for name, missing := range map[string]bool{"Poster": d.Poster == nil, "Reader": d.Reader == nil, "Inv": d.Inv == nil,
		"Replies": d.Replies == nil, "Mem": d.Mem == nil, "Incidents": d.Incidents == nil, "Postmortems": d.Postmortems == nil, "Drafter": d.Drafter == nil} {
		if missing {
			panic("slackapp: Deps." + name + " is required")
		}
	}
	if d.LearnReaction == "" {
		d.LearnReaction = "white_check_mark"
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if len(d.Allowed) == 0 {
		slog.Warn("SLACK_ALLOWED_USERS not set — anyone in a channel the bot is in can mention it and ✅-learn.")
	}
	return &App{Deps: d, tourSeen: map[string]bool{}}
}

// Wait blocks until the accepted turns and button presses are over: shutdown and tests.
func (a *App) Wait() { a.bg.Wait() }

// MayUseAgent is SLACK_ALLOWED_USERS (TS slackUserAllowed): being in the channel is not enough to
// drive the agent. Empty = everyone, as before the allowlist existed. Once set, on-call and approvers
// are admitted too, so the people the agent pages are never locked out of answering it. "" is a user
// the event did not name.
func (a *App) MayUseAgent(user string) bool {
	return people.MayUse(user, a.Allowed, a.Oncall, a.Approvers)
}

// Reaction is the ✅ (SLACK_LEARN_REACTION) on a message in an incident thread: the same flow as
// `@agent learn`.
func (a *App) Reaction(ctx context.Context, r slackx.Reaction) {
	ctx, stop := a.TurnCtx(ctx) // see App
	defer stop()
	if r.Name != a.LearnReaction || r.ItemType != "message" || r.Channel == "" || r.TS == "" {
		return
	}
	a.learnByReaction(ctx, r.Channel, r.TS, orUnknown(r.User))
}

// Action routes a button press: the RCA feedback buttons are the app's, anything else is OnAction's.
// Wait covers it, so an approved write in flight at shutdown finishes its row before main returns.
func (a *App) Action(ctx context.Context, x slackx.Action) {
	a.bg.Add(1)
	defer a.bg.Done()
	ctx, stop := a.TurnCtx(ctx) // see App
	defer stop()
	switch x.ID {
	case feedback.RCAConfirm, feedback.RCACorrect:
		(&feedback.Flow{Host: feedbackHost{a}, Poster: a.Poster}).Handle(ctx, feedback.Click{
			User: x.User, Channel: x.Channel, TS: x.TS, ThreadTS: x.ThreadTS, Text: x.Text, Value: x.Value,
			Confirmed: x.ID == feedback.RCAConfirm,
		})
	default:
		if a.OnAction == nil || !a.OnAction(ctx, x) {
			slog.DebugContext(ctx, "[slack] button press nobody owns", "action", x.ID)
		}
	}
}

// Begin is how a decision that arrives from outside Slack (the dashboard's) joins what shutdown waits for: it
// is tracked by Wait and runs on the drain's context, like a click. ok is false once the drain has ended, when
// nothing new may start. Call done when the decision's work is over.
func (a *App) Begin(parent context.Context) (ctx context.Context, done func(), ok bool) {
	if a.Draining() {
		return nil, nil, false
	}
	a.bg.Add(1)
	ctx, stop := a.TurnCtx(parent)
	return ctx, func() { stop(); a.bg.Done() }, true
}

// feedbackHost is the feedback flow's view of the app.
type feedbackHost struct{ a *App }

func (h feedbackHost) MayUseAgent(user string) bool { return h.a.MayUseAgent(user) }

func (h feedbackHost) RootCauseOf(ctx context.Context, id int64) (string, error) {
	_, rc, found, err := h.a.Incidents.RootCauseOf(ctx, id)
	if err != nil || !found {
		return "", err
	}
	return rc, nil
}

func (h feedbackHost) StoreFeedback(ctx context.Context, id int64, fb incidents.Feedback) (incidents.FeedbackResult, error) {
	return h.a.Incidents.StoreFeedback(ctx, id, fb)
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func (a *App) say(ctx context.Context, channel, thread, text string) {
	if _, err := a.Poster.Post(ctx, slackx.Message{Channel: channel, ThreadTS: thread, Text: text}); err != nil {
		slog.WarnContext(ctx, "[slack] post failed", "thread", thread, "err", err)
	}
}
