package approval

import (
	"context"
	"errors"
	"log/slog"

	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

// Decision is how a decision from the dashboard ended, as far as the caller is told.
type Decision int

// The decisions. Executing and Rejected are answers to a decision that won the claim; the rest are refusals.
const (
	Executing      Decision = iota + 1 // claimed; the write runs after the answer
	Rejected                           // the row was flipped
	Expired                            // the approval window had passed: the row is closed, nothing ran
	AlreadyDecided                     // somebody decided first, in Slack or on the dashboard
	NotFound                           // no such fix
)

var (
	// ErrStopping: the agent is shutting down and starts nothing new, claimed or not.
	ErrStopping = errors.New("approval: the agent is shutting down")
	// ErrNoDecisions: this flow has no way to track a decision's work, so it takes none.
	ErrNoDecisions = errors.New("approval: decisions from the dashboard are not wired")
)

// Decide is the dashboard's door to a card: the same claim a click takes, with another caller. by is
// remediation.DashboardUser's. The answer comes after the claim and before the write: an approval's run, the
// card, the note and the check follow on the context Begin gave, which shutdown waits for. A decision that
// arrives while the agent stops is refused before the claim, so it never leaves a claimed row nobody runs.
// The error is a failed claim, ErrStopping or ErrNoDecisions; every refusal is a Decision.
func (f *Flow) Decide(ctx context.Context, id int64, by string, approve bool) (Decision, error) {
	if f.Begin == nil {
		return 0, ErrNoDecisions
	}
	ctx, done, ok := f.Begin(ctx)
	if !ok {
		return 0, ErrStopping
	}
	d, then, err := f.claimed(ctx, id, by, approve)
	if then == nil {
		done()
		return d, err
	}
	go func() {
		defer done()
		if err := safe.Call(ctx, "dashboard decision", func() error { then(); return nil }); err != nil {
			slog.ErrorContext(ctx, "[remediation] a decision's follow-up failed", "remediation", id, "err", err)
		}
	}()
	return d, nil
}

// claimed decides, synchronously and through the claim alone, and returns what is left to do after the answer.
func (f *Flow) claimed(ctx context.Context, id int64, by string, approve bool) (Decision, func(), error) {
	if !approve {
		text, kind, err := f.Remediation.Decline(ctx, id, by)
		switch {
		case err != nil:
			return 0, nil, err
		case kind == remediation.ClaimWon:
			return Rejected, func() { f.showRejected(ctx, id, text) }, nil
		}
		return refused(kind), nil, nil
	}
	claim, err := f.Remediation.Claim(ctx, id, by)
	switch {
	case err != nil:
		return 0, nil, err
	case claim.Kind == remediation.ClaimWon:
		return Executing, func() { f.run(ctx, id, by, claim) }, nil
	case claim.Kind == remediation.ClaimExpired:
		// The claim closed the row, so the sweep will not see this card: say here what a late click says.
		return Expired, func() {
			f.settle(ctx, id, f.spotOf(ctx, id), remediation.ExecResult{Text: remediation.RefusalText(claim.Kind)})
		}, nil
	}
	return refused(claim.Kind), nil, nil
}

func refused(k remediation.ClaimKind) Decision {
	if k == remediation.ClaimNone {
		return NotFound
	}
	return AlreadyDecided
}

func (f *Flow) run(ctx context.Context, id int64, by string, claim remediation.ClaimResult) {
	s := f.spotOf(ctx, id)
	if s.ts != "" { // progress is a change to the card; with no card of its own the result alone is posted
		if err := f.setCard(ctx, s, remediation.ProgressText(id, by)); err != nil {
			slog.WarnContext(ctx, "[remediation] could not show progress on the card", "remediation", id, "err", err)
		}
	}
	f.settle(ctx, id, s, f.Remediation.Run(ctx, id, by, claim))
}

func (f *Flow) showRejected(ctx context.Context, id int64, text string) {
	s := f.spotOf(ctx, id)
	ctx, cancel := finishCtx(ctx)
	defer cancel()
	if err := f.setCard(ctx, s, text); err != nil {
		slog.ErrorContext(ctx, "[remediation] could not show the rejection on the card", "remediation", id, "err", err)
	}
	f.note(ctx, s.thread, text)
}

// spotOf is where the fix's card is; a failed read is logged and leaves nowhere to say it, which costs a card
// update and never the write.
func (f *Flow) spotOf(ctx context.Context, id int64) spot {
	ctx, cancel := finishCtx(ctx)
	defer cancel()
	ch, ts, th, err := f.Cards.Place(ctx, id)
	if err != nil {
		slog.ErrorContext(ctx, "[remediation] could not find the card", "remediation", id, "err", err)
		return spot{}
	}
	return spot{channel: ch, ts: ts, thread: th}
}
