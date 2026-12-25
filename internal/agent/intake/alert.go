package intake

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/internal/agent/replytext"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/safe"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// alert is investigateAlertInBackground, under the thread's lock and the semaphore: read what the
// model starts from, run it, post the answer, store the incident, then the checks that follow.
// *stored is set the moment the incident row exists: Finish closes it if a resolve beat it there.
// posted untracks the run once its answer is in the thread.
func (w *Worker) alert(ctx context.Context, job Job, stored *bool, posted func()) error {
	a := w.prepare(ctx, job)
	rca, meta, err := a.investigate(ctx)
	if err != nil {
		return err
	}
	rca = a.withoutPreface(ctx, rca)
	if err := a.post(ctx, rca, meta); err != nil {
		return err // TS lets it unwind the investigation: no incident row, an error line in the thread
	}
	// The answer is in the thread: the run is no longer work a drain could lose (no "no RCA was posted"
	// notice under it, no resume job for a second RCA), and its record lands even if the drain ends now.
	posted()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), CleanupTimeout)
	defer cancel()
	if err := w.Memory.MarkRcaSent(sctx, job.ThreadTs); err != nil {
		slog.WarnContext(ctx, "could not mark the thread's RCA as sent", "thread", job.ThreadTs, "err", err)
	}
	id := a.store(sctx, rca)
	*stored = id != 0
	// Its own budget, not the store's 10 s: Propose is an LLM call plus reads. WithoutCancel because the
	// posted answer untracked the run, so a drain with nothing else open ends at once and cancels the turn
	// ctx. This timeout (300 s) outlives the grace period, so Cutoff ends it once shutdown can wait no
	// longer (I2): it stops through its own ctx, not a SIGKILL mid-write.
	actx, acancel := context.WithTimeout(context.WithoutCancel(ctx), w.afterStoreTimeout())
	defer acancel()
	if w.Cutoff != nil {
		defer context.AfterFunc(w.Cutoff, acancel)()
	}
	w.afterStore(actx, a, rca, id)
	return nil
}

// investigate runs the model. The alert's own cluster label binds the thread; none, or one the registry
// does not know, investigates with no Kubernetes at all; a registered VM is a VM incident instead.
func (a *alertRun) investigate(ctx context.Context) (string, *loop.RunMeta, error) {
	w, job := a.w, a.job
	cl := alertCluster(job.Labels, w.r.Reg)
	_ = w.Memory.SetChannel(ctx, job.ThreadTs, job.Channel) // best effort, as the binding below
	if cl != nil && *cl != "" {
		_ = w.Memory.SetCluster(ctx, job.ThreadTs, *cl)
	}
	var vm *loop.VMTarget
	if (cl == nil || *cl == "") && w.VMFor != nil {
		vm = w.VMFor(ctx, job.Labels)
	}
	o := loop.InvestigateOptions{
		Mode: loop.ModeAlert, Trigger: job.IssueText, Grounding: a.grounding(), Namespace: job.Labels["namespace"],
		Cluster: cl, VM: vm,
	}
	if a.prior != nil {
		o.MaxIterations = &w.Repeat.MaxIterations
	}
	var meta *loop.RunMeta
	o.OnComplete = func(m loop.RunMeta) { meta = &m }
	update, stop := a.progress(ctx)
	o.OnProgress = update
	answer, err := w.Runner.Investigate(ctx, job.ThreadTs, a.issue, o)
	stop()
	if err != nil {
		return "", nil, err
	}
	// The notice has served its purpose; left alone it would sit above the RCA still claiming a round runs.
	a.notice(ctx, ":pepe-perfect: Investigation complete.")
	return blocks.ToMrkdwn(answer), meta, nil
}

// progress is one message updated in place, never a post per round: a four-round investigation would
// push the alert itself off the screen. Updates go out in order on their own goroutine, a failed or
// dropped one is only a lost progress line, and stop waits for the last one.
func (a *alertRun) progress(ctx context.Context) (update func(round int, tools []string), stop func()) {
	if a.job.NoticeTs == "" {
		return nil, func() {}
	}
	ch := make(chan string, 64)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for text := range ch {
			a.notice(ctx, text)
		}
	}()
	update = func(round int, tools []string) {
		text := fmt.Sprintf(":pepe-hacker: Investigating, round %d", round)
		if len(tools) > 0 {
			text += " — " + strings.Join(tools, ", ")
		}
		select {
		case ch <- text:
		default:
		}
	}
	var once sync.Once
	return update, func() { once.Do(func() { close(ch); wg.Wait() }) }
}

func (a *alertRun) notice(ctx context.Context, text string) {
	if a.job.NoticeTs == "" {
		return
	}
	if err := a.w.r.Poster.Update(ctx, slackx.Message{Channel: a.job.Channel, TS: a.job.NoticeTs, Text: text}); err != nil {
		slog.DebugContext(ctx, "progress notice update failed", "thread", a.job.ThreadTs, "err", err)
	}
}

// withoutPreface is the finished text without what the model said before its report, so the thread and the
// store get the same text. The trace says how much went, never what.
func (a *alertRun) withoutPreface(ctx context.Context, rca string) string {
	out, n := rcatext.StripPreface(rca)
	if n > 0 {
		a.w.gate(ctx, a.job.ThreadTs, "rca-preface", "cut", fmt.Sprintf("%d characters before the report", n), nil)
	}
	return out
}

// post sends the answer. Format-agnostic on purpose: a first occurrence gets the full RCA card, while a
// recognised recurrence may be a concise conversational reply, and forcing it back into the template
// through a reformat call produced garbage twice. Storing and remediation do not need the template.
func (a *alertRun) post(ctx context.Context, rca string, meta *loop.RunMeta) error {
	w, job := a.w, a.job
	structured := rcatext.IsRCAResponse(rca) && rcatext.Section(rca, "Root Cause") != ""
	w.gate(ctx, job.ThreadTs, "rca-structure", map[bool]string{true: "card", false: "conversation"}[structured], "", nil)
	if structured {
		return PostRca(ctx, w.r.Poster, job.Channel, job.ThreadTs, rca, a.card(ctx, rca, meta))
	}
	slog.InfoContext(ctx, "alert response without RCA structure (recurrence shortcut?) — posting as conversation", "thread", job.ThreadTs)
	return postParts(ctx, w.r.Poster, job.Channel, job.ThreadTs, rca)
}

// card is the RCA card: its cluster badge and footer, then the recent changes.
func (a *alertRun) card(ctx context.Context, rca string, meta *loop.RunMeta) []blocks.Block {
	cl := ""
	if p := alertCluster(a.job.Labels, a.w.r.Reg); p != nil {
		cl = *p
	}
	footer := ""
	if meta != nil {
		footer = blocks.FormatRunFooter(blocks.RunFooter{DurationMs: meta.DurationMs, Rounds: meta.Rounds, ToolCalls: meta.ToolCalls,
			Model: meta.Model, Backend: meta.Backend, Route: meta.Route, Descended: meta.Descended,
			Cluster: cl, ViaBridge: cl != "" && cl != a.w.r.Reg.Local})
	}
	bs := blocks.RcaCard(rca, footer, cl)
	if a.changes != nil {
		if b, ok := changes.RenderForSlack(a.changes); ok {
			bs = append(bs, b)
		}
	}
	slog.InfoContext(ctx, "RCA card", "blocks", len(bs), "dividers", countType(bs, "divider"), "sections", countType(bs, "section"),
		"tables", countType(bs, "table"), "longest", longestText(bs))
	return bs
}

func countType(bs []blocks.Block, t string) int {
	n := 0
	for _, b := range bs {
		if b.Type() == t {
			n++
		}
	}
	return n
}

// longestText is the longest block text: a section over Slack's 3000 is the one way a card fails outright.
func longestText(bs []blocks.Block) int {
	longest := 0
	for _, b := range bs {
		for _, f := range b {
			if t, ok := f.Val.(blocks.Block); ok && f.Key == "text" {
				for _, tf := range t {
					if s, ok := tf.Val.(string); ok && tf.Key == "text" {
						longest = max(longest, jsstr.Len16(s))
					}
				}
			}
		}
	}
	return longest
}

// store writes the incident; 0 when it could not be (the investigation still ends well: the thread has
// its RCA).
func (a *alertRun) store(ctx context.Context, rca string) int64 {
	in := incidents.Incident{Labels: a.job.Labels, RCA: rca, Channel: a.job.Channel, ThreadTs: a.job.ThreadTs,
		AlertSeverity: a.job.AlertSeverity, Subjects: a.job.ChangeScope.ServiceSubjects, AlertStartedAt: &a.at}
	if a.changes != nil {
		in.Changes = a.changes // a typed nil would store a JSON null, not NULL
	}
	id, err := a.w.Incidents.Store(ctx, in)
	if err != nil {
		slog.ErrorContext(ctx, "failed to store incident", "thread", a.job.ThreadTs, "err", err)
		return 0
	}
	if id != 0 && a.prior != nil {
		if err := a.w.Incidents.MarkRepeat(ctx, id, a.prior.ID); err != nil {
			slog.WarnContext(ctx, "could not mark incident as a recurrence", "incident", id, "of", a.prior.ID, "err", err)
		}
	}
	return id
}

// afterStore is everything that follows the store, each best-effort and never blocking the flow.
func (w *Worker) afterStore(ctx context.Context, a *alertRun, rca string, id int64) {
	job := a.job
	w.WarnIfUngrounded(ctx, job.Channel, job.ThreadTs, rca, a.grounding())
	stepEnded(ctx, job.ThreadTs, "grounding warning")
	w.NotifyIfLowConfidence(ctx, job.Channel, job.ThreadTs, rca)
	stepEnded(ctx, job.ThreadTs, "low-confidence ping")
	if id == 0 {
		return
	}
	w.proposal(ctx, a, rca, id)
	// The last step, also for an answer that asked for input: the headline is for the page, not the card.
	if w.Summarize != nil {
		// A panic costs the headline and nothing else: safe.Call logs it, and the turn ends as it would without the step.
		_ = safe.Call(ctx, "headline and cause", func() error { return w.Summarize(ctx, id) }) // Summarize logs its own failure
		stepEnded(ctx, job.ThreadTs, "headline and cause")
	}
}

// proposal is the remediation proposal step.
func (w *Worker) proposal(ctx context.Context, a *alertRun, rca string, id int64) {
	job := a.job
	// The alert path is otherwise ungated, an alert firing IS the evidence. The one answer that cannot
	// support a card reached no conclusion and asked the human for the input it already had (incident
	// 143: it still became a card proposing a rolling restart of a workload the run never looked at).
	if q, asked := replytext.AnswerAsksForInput(rca); asked {
		slog.WarnContext(ctx, "no proposal call — the answer asked for input instead of concluding", "thread", job.ThreadTs, "question", q)
		return
	}
	if w.Proposer != nil {
		w.Proposer.Propose(ctx, Proposal{Channel: job.Channel, ThreadTs: job.ThreadTs, IncidentID: id, Labels: job.Labels,
			RCA: rca, Timeline: a.timeline, Memory: a.memory})
		stepEnded(ctx, job.ThreadTs, "remediation proposal")
	}
}

// stepEnded makes a step that ran out of budget (or was cut) a warning, never a silent no-op.
func stepEnded(ctx context.Context, thread, step string) {
	if err := ctx.Err(); err != nil {
		slog.WarnContext(ctx, "step after the store did not finish", "thread", thread, "step", step, "err", err)
	}
}

func (w *Worker) afterStoreTimeout() time.Duration {
	if w.InvestigationTimeout > 0 {
		return w.InvestigationTimeout
	}
	return 300 * time.Second
}
