package intake

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// alertRun is one alert investigation: the job, what code read before the model started, and what the
// model answered with.
type alertRun struct {
	w   *Worker
	job Job
	at  time.Time // the alert's start

	changes  *changes.ChangeTimeline
	timeline string // the framed change timeline the model reads
	memory   string // prior incidents and what was remediated about them
	prior    *incidents.PriorIncident
	issue    string // the message the model gets
}

// prepare reads what the investigation starts from: recall, the change timeline, a recurrence. All of
// it best-effort: none of it may block the investigation.
func (w *Worker) prepare(ctx context.Context, job Job) *alertRun {
	a := &alertRun{w: w, job: job, at: w.alertAt(job)}
	var incidentsText, remediated string
	var wg sync.WaitGroup
	var pmu sync.Mutex
	var panicked any
	// A panic in one of the three reads cannot unwind this goroutine's caller from another goroutine:
	// it is carried back and raised here, where the turn's Guard turns it into the error line. Its own
	// stack is logged here: the re-raise starts a new one.
	read := func(f func()) {
		defer wg.Done()
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, "alert read panicked", "thread", job.ThreadTs, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
				pmu.Lock()
				panicked = r
				pmu.Unlock()
			}
		}()
		f()
	}
	wg.Add(3)
	go read(func() { incidentsText = a.recall(ctx) })
	go read(func() {
		if w.Remediations != nil {
			remediated = w.Remediations(ctx, job.Labels)
		}
	})
	go read(func() { a.changes = a.collect(ctx) })
	wg.Wait()
	if panicked != nil {
		panic(panicked)
	}
	a.memory = joinNonEmpty(incidentsText, remediated)
	a.prior = w.recentRepeat(ctx, job)
	if a.prior != nil {
		slog.InfoContext(ctx, "alert recurs from an earlier incident", "alert", job.Labels["alertname"], "thread", job.ThreadTs,
			"incident", a.prior.ID, "maxIterations", w.Repeat.MaxIterations)
		if _, err := w.r.Poster.Post(ctx, slackx.Message{Channel: job.Channel, ThreadTS: job.ThreadTs,
			Text: incidents.RepeatLine(*a.prior, w.r.Now(), w.Repeat.MaxIterations)}); err != nil {
			slog.DebugContext(ctx, "recurrence line failed", "thread", job.ThreadTs, "err", err)
		}
	}
	a.timeline = a.frame(ctx)
	a.issue = a.message()
	return a
}

func (w *Worker) alertAt(job Job) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, job.ChangeScope.AlertAt); err == nil {
		return t
	}
	return w.r.Now()
}

func (a *alertRun) recall(ctx context.Context) string {
	s, err := a.w.Incidents.RecallIncidents(ctx, a.job.Labels, a.job.IssueText)
	if err != nil {
		return ""
	}
	return s
}

func (a *alertRun) collect(ctx context.Context) *changes.ChangeTimeline {
	if a.w.Collect == nil {
		return nil
	}
	t, err := a.w.Collect(ctx, a.job.Labels, a.at, a.job.ChangeScope.Subjects, a.job.ThreadTs)
	if err != nil {
		slog.WarnContext(ctx, "change timeline failed", "thread", a.job.ThreadTs, "err", err)
		return nil
	}
	return t
}

// recentRepeat is the incident this group recurs from: same alertname and subject, resolved within the
// window, with a root cause. nil when off, or none.
func (w *Worker) recentRepeat(ctx context.Context, job Job) *incidents.PriorIncident {
	key, ok := incidents.RepeatKey(job.Labels, job.ChangeScope.ServiceSubjects)
	name := job.Labels["alertname"]
	if w.Repeat.WindowHours == 0 || !ok || name == "" {
		return nil
	}
	rows, err := w.Incidents.ResolvedRecently(ctx, name, w.Repeat.WindowHours, incidents.ScopeFor(job.Labels, w.r.Reg))
	if err != nil {
		return nil
	}
	for _, r := range rows {
		if k, ok := incidents.RepeatKey(r.GroupLabels, r.Subjects); ok && k == key {
			return &incidents.PriorIncident{ID: r.ID, CreatedAt: r.CreatedAt, ResolvedAt: r.ResolvedAt, RootCause: r.RootCause}
		}
	}
	return nil
}

// frame is the change timeline as the model reads it: change timeline text re-renders commit messages
// and env values, so it passes the injection detector and is framed as data, never blocked.
func (a *alertRun) frame(ctx context.Context) string {
	raw := ""
	if a.changes != nil {
		raw = changes.RenderForModel(a.changes)
	}
	var names []string
	if a.w.ToolNames != nil {
		names = a.w.ToolNames(ctx)
	}
	framed, hits := changes.FrameChangeTimeline(raw, names)
	if len(hits) > 0 {
		slog.WarnContext(ctx, "possible prompt injection in change timeline — framed as data, not blocked", "thread", a.job.ThreadTs, "hits", strings.Join(hits, ", "))
	}
	return framed
}

// message is the model's first message. The [SOURCE: ...] marker is the deterministic mode signal for
// the system prompt: only Alertmanager-driven messages carry it, which means mandatory investigation
// mode; a human mention has none and is conversation-first.
func (a *alertRun) message() string {
	msg := "[SOURCE: Alertmanager webhook — automated incident investigation]" + a.job.Delegation + "\n\n"
	if a.prior != nil {
		msg += incidents.RepeatNotice(*a.prior, a.w.r.Now(), a.w.Repeat.MaxIterations) + "\n\n"
	}
	if ctxt := joinNonEmpty(a.timeline, a.memory); ctxt != "" {
		return msg + ctxt + "\n\n---\n\n" + a.job.IssueText
	}
	return msg + a.job.IssueText
}

// grounding is the evidence the answer is held to: what warnIfUngrounded is given too, so the gate and
// the warning agree.
func (a *alertRun) grounding() string {
	if a.timeline == "" {
		return a.job.IssueText
	}
	return a.job.IssueText + "\n" + a.timeline
}

func joinNonEmpty(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "\n\n")
}
