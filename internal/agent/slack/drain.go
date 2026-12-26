package slack

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Kinds of accepted work.
const (
	KindMention = "mention"
	KindAlert   = "alert"
)

// Accepted is work this pod took and has not finished.
type Accepted struct {
	Channel  string
	ThreadTs string
	Kind     string
	Resume   *alerts.ResumeJob // an alert's job, kept for the next pod when it is cut
	Own      bool              // work the agent started itself (a merged alert's follow-up, an automatic postmortem): no person waits for it
}

// RestartNotice is said in the thread that will otherwise never hear back (TS RESTART_NOTICE).
var RestartNotice = map[string]string{
	KindMention: "⚠️ I restarted before I could answer this, so nothing was posted for it. Mention me again to re-run it.",
	KindAlert:   "⚠️ I restarted before this investigation finished, so no RCA was posted. Mention me in this thread to investigate it again.",
}

// OwnRestartNotice is said for work the agent started itself: nobody mentioned it, so nobody is asked to.
const OwnRestartNotice = "⚠️ I restarted before I could finish a follow-up on this thread, so nothing was posted for it."

// ResumeNotice is for an alert whose job was kept: the next pod picks it up (TS RESUME_NOTICE).
const ResumeNotice = "⚠️ I restarted before this investigation finished. I will pick it up again in this thread once I am back (within 30 minutes) if the alert is still firing — after that, mention me to investigate it again."

// InFlightWork tracks what this pod has accepted so a shutdown can wait for it and name what it
// cut. Ctx is the context every tracked turn must run on: it is cancelled at the END of Drain's
// budget, never at its start, so work that can finish inside the budget is left alone.
type InFlightWork[T any] struct {
	// Timer is the budget clock (nil = real time); tests inject a channel they fire by hand.
	Timer func(d time.Duration) (fired <-chan time.Time, stop func())

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	work    map[uint64]T // keyed by tracking order
	seq     uint64
	changed chan struct{} // closed and replaced whenever work shrinks
}

func NewInFlightWork[T any]() *InFlightWork[T] {
	ctx, cancel := context.WithCancel(context.Background())
	return &InFlightWork[T]{ctx: ctx, cancel: cancel, work: map[uint64]T{}, changed: make(chan struct{})}
}

func (w *InFlightWork[T]) Ctx() context.Context { return w.ctx }

// Track registers meta and returns done, to call (once; later calls are no-ops) when the work is
// over, however it ended. Work Drain has already cut is not reported again by done.
func (w *InFlightWork[T]) Track(meta T) (done func()) {
	w.mu.Lock()
	w.seq++
	key := w.seq
	w.work[key] = meta
	w.mu.Unlock()
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if _, ok := w.work[key]; ok {
			delete(w.work, key)
			close(w.changed)
			w.changed = make(chan struct{})
		}
	}
}

// Drain waits up to budget for tracked work to finish and returns what is still running, then
// cancels Ctx. The cut list is taken under the same lock done() uses, so a turn finishing as the
// budget expires is either finished or cut, exactly one. The cut list is in tracking order.
func (w *InFlightWork[T]) Drain(budget time.Duration) []T {
	defer w.cancel()
	fired, stop := w.timer(budget)
	defer stop()
	for {
		w.mu.Lock()
		if len(w.work) == 0 {
			w.mu.Unlock()
			return nil
		}
		ch := w.changed
		w.mu.Unlock()
		select {
		case <-ch:
		case <-fired:
			w.mu.Lock()
			defer w.mu.Unlock()
			keys := make([]uint64, 0, len(w.work))
			for k := range w.work {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			cut := make([]T, 0, len(keys))
			for _, k := range keys {
				cut = append(cut, w.work[k])
				delete(w.work, k)
			}
			return cut
		}
	}
}

func (w *InFlightWork[T]) timer(d time.Duration) (<-chan time.Time, func()) {
	if w.Timer != nil {
		return w.Timer(d)
	}
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// CutNotifier says what happened to cut work: one notice per thread, an alert's job kept first.
type CutNotifier struct {
	Poster   slackx.Poster
	Resume   *alerts.ResumeQueue
	InFlight *alerts.InFlight
	Forget   func(threadTs string) // drops this pod's own record of the unstored alert (nil = none)
	Now      func() time.Time      // nil = time.Now
}

// TurnCut reports whether a turn ended because the drain cut it: it ended in an error and turnCtx
// (the ctx the turn ran on, from TurnCtx) is done, whatever the error says: a backend that wraps
// nothing still failed because the turn was cut. Handlers skip their user-facing error then; the
// notice or resume job is the thread's one message.
func TurnCut(turnCtx context.Context, err error) bool {
	return err != nil && turnCtx.Err() != nil
}

// TurnCtx is parent's values on drain's cancellation: a turn must outlive the request or event that
// started it, but not the shutdown. drain is InFlightWork.Ctx, cancelled at the END of the drain;
// nil = no drain (the turn ignores cancellation). Call stop when the turn is over.
func TurnCtx(parent, drain context.Context) (ctx context.Context, stop context.CancelFunc) {
	c, cancel := context.WithCancel(context.WithoutCancel(parent))
	if drain == nil {
		return c, cancel
	}
	unhook := context.AfterFunc(drain, cancel)
	return c, func() { unhook(); cancel() }
}

// WaitingNotice ends the resume notice when somebody asked something in the thread behind the cut alert.
const WaitingNotice = " Whoever asked something here in the meantime: mention me again."

// Notify handles the work Drain returned (TS SlackApp.drain after the wait). A thread is told once. An alert's
// job is kept whenever one of the thread's cut entries has one, whichever was tracked last (a mention or a
// question queued behind it must not cost the investigation); otherwise the last tracked entry names the
// notice. ctx must be live (not InFlightWork.Ctx(), which Drain has cancelled) or nothing is posted or kept.
// It posts only the notice, never an error.
func (n *CutNotifier) Notify(ctx context.Context, cut []Accepted) {
	if len(cut) == 0 {
		return
	}
	type thread struct {
		pick   Accepted
		waited bool // somebody besides the alert was cut here too
	}
	threads := map[string]*thread{}
	var order []string
	for _, w := range cut {
		k := w.Channel + "/" + w.ThreadTs
		t, ok := threads[k]
		if !ok {
			order, t = append(order, k), &thread{pick: w}
			threads[k] = t
		}
		if w.Kind != KindAlert && !w.Own {
			t.waited = true
		}
		// cut is in tracking order: the last tracked wins; a job before any, a person's turn before the agent's own
		if rank(w) >= rank(t.pick) {
			t.pick = w
		}
	}
	slog.Warn("[slack] shutting down with investigations unfinished", "unfinished", len(cut), "threads", len(threads))
	var wg sync.WaitGroup
	for _, k := range order {
		wg.Add(1)
		go func(t *thread) {
			defer wg.Done()
			n.one(ctx, t.pick, t.waited)
		}(threads[k])
	}
	wg.Wait()
}

// rank is how much a cut entry has a claim on its thread's notice.
func rank(w Accepted) int {
	switch {
	case w.Resume != nil:
		return 2
	case !w.Own:
		return 1
	}
	return 0
}

func (n *CutNotifier) one(ctx context.Context, w Accepted, waited bool) {
	kept := false
	if w.Kind == KindAlert {
		if w.Resume != nil {
			now := time.Now
			if n.Now != nil {
				now = n.Now
			}
			j := *w.Resume
			j.CutAt = now().UnixMilli()
			kept = n.Resume.Save(ctx, j)
		}
		if n.Forget != nil {
			n.Forget(w.ThreadTs)
		}
		n.InFlight.Remove(ctx, w.ThreadTs)
	}
	text := RestartNotice[w.Kind]
	if w.Own {
		text = OwnRestartNotice
	}
	if kept {
		text = ResumeNotice
		if waited {
			text += WaitingNotice
		}
	}
	if _, err := n.Poster.Post(ctx, slackx.Message{Channel: w.Channel, ThreadTS: w.ThreadTs, Text: text}); err != nil {
		slog.Error("[slack] restart notice not posted", "thread", w.ThreadTs, "error", err)
		return
	}
	if kept {
		slog.Info("[resume] thread kept for the next pod", "thread", w.ThreadTs)
	}
}
