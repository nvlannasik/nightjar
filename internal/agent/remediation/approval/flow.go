// Package approval is the Slack side of guarded remediation: the proposal after an alert or a mention,
// the approval card, the approve and reject clicks, and the verification poller that posts verdicts and
// closes expired cards. The decisions (gates, claim, execute, verify) are the remediation package's; this
// package only posts, and never executes anything but through Remediation.Execute (a click) or Claim and Run
// (the dashboard's decision), which claim once and run only a won claim.
package approval

import (
	"context"
	"log/slog"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/intake"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/people"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/proposal"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/internal/agent/slackapp"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Remediation is the half of *remediation.Remediator the Slack flow drives.
type Remediation interface {
	Propose(ctx context.Context, incidentID *int64, labels map[string]string, rca string, o remediation.ProposeOptions) (remediation.Outcome, error)
	Execute(ctx context.Context, id int64, approvedBy string) (remediation.ExecResult, error)
	Reject(ctx context.Context, id int64, by string) (string, error)
	// Claim, Run and Decline are the dashboard's door: Execute taken apart, and Reject that says why not.
	Claim(ctx context.Context, id int64, approvedBy string) (remediation.ClaimResult, error)
	Run(ctx context.Context, id int64, approvedBy string, claim remediation.ClaimResult) remediation.ExecResult
	Decline(ctx context.Context, id int64, by string) (string, remediation.ClaimKind, error)
	// Lapsed names a refused claim: the row was closed because its window passed.
	Lapsed(ctx context.Context, id int64) (bool, error)
	ScheduleCheck(ctx context.Context, id int64, channel, threadTS string, t remediation.Target, cluster string)
	ScheduleAwaiting(ctx context.Context, id int64, channel, threadTS string, a remediation.ApplyWatch)
	RunDueChecks(ctx context.Context) remediation.Tick
}

// Cards remembers where a card was posted, so the expiry sweep can close the message, and says where it is
// for a decision the dashboard takes: *remediation.Store.
type Cards interface {
	RecordCard(ctx context.Context, id int64, channel, ts, threadTS string)
	Place(ctx context.Context, id int64) (channel, ts, thread string, err error)
}

var (
	_ Remediation = (*remediation.Remediator)(nil)
	_ Cards       = (*remediation.Store)(nil)
)

// Flow is TS RemediationFlow. Remediation, Poster and Cards are required; the rest may be nil.
type Flow struct {
	Remediation Remediation
	Poster      slackx.Poster
	Cards       Cards
	// Gates records the proposal's fate on the Harness page (gate `proposal`).
	Gates intake.GateRecorder
	// Note tells the agent what happened outside its conversation (TS noteInThread: a `[system note]`
	// assistant message in the thread's memory), so a follow-up is answered truthfully.
	Note func(ctx context.Context, thread, note string)
	// Approvers is who may click, and who a card mentions (ApproversOf). Empty: anyone may decide.
	Approvers []string
	// ThreadCluster is the cluster a card states above its buttons; set only in multi-cluster strict mode,
	// "" = none. nil = single-cluster, the card is unchanged.
	ThreadCluster func(ctx context.Context, thread string) string
	// Begin is how a decision from the dashboard joins what shutdown waits for: it returns the context the
	// decision's work runs on and the func to call when that work is over, or false once nothing new may
	// start. nil = the dashboard may not decide (Decide refuses).
	Begin func(ctx context.Context) (context.Context, func(), bool)
	// PollEvery is REMEDIATION_VERIFY_POLL_SECONDS (zero: 30 s).
	PollEvery time.Duration
	// AfterTick is the rest of TS's verification tick (incident reconcile, trace retention): it runs after
	// Tick in every Poll pass, under the pass's bound and its own recover. nil = nothing.
	AfterTick func(ctx context.Context)
}

var (
	_ intake.Proposer   = (*Flow)(nil)
	_ slackapp.Proposer = (*Flow)(nil)
)

// ApproversOf is SLACK_APPROVER_USERS, falling back to SLACK_ONCALL_USERS: the same list the buttons
// enforce and the card mentions.
func ApproversOf(approvers, oncall []string) []string { return people.ApproversOf(approvers, oncall) }

// Propose is maybeProposeRemediation after an alert's incident was stored. The context is the change
// timeline, the recall block (cut to 1600 characters here, as TS's caller does) and the RCA.
func (f *Flow) Propose(ctx context.Context, p intake.Proposal) {
	id := p.IncidentID
	f.propose(ctx, p.Channel, p.ThreadTs, &id, p.Labels, proposal.AlertContext(p.Timeline, proposal.CapMemory(p.Memory), p.RCA),
		remediation.ProposeOptions{Thread: p.ThreadTs})
}

// ProposeAfterMention is proposeAfterMention: is a card worth proposing after this reply? Logged on BOTH
// branches (only the skip was logged once, and a card that should never have been proposed left no trace).
// The checks ride on the skip line, the branch whose cause used to need a trip into Redis.
func (f *Flow) ProposeAfterMention(ctx context.Context, p slackapp.MentionProposal) {
	offer := loop.ParseOffer(p.Offer) // Offer is the thread's last assistant text: it still carries the [OFFER] line
	gate := proposal.WorthProposing(p.UserText, p.Reply, p.IsRCA, p.PreviousReply, offer)
	if gate.Propose {
		slog.InfoContext(ctx, "[remediation] proposing for thread "+p.ThreadTs+" — "+gate.Reason)
	} else {
		slog.InfoContext(ctx, "[remediation] no proposal call for thread "+p.ThreadTs+" — "+gate.Reason+" | "+
			proposal.ExplainGate(p.UserText, p.Reply, p.PreviousReply, offer))
		return
	}
	// the offer names the exact object; on a bare "ya" the user text names nothing, and the evidence is a turn back
	f.propose(ctx, p.Channel, p.ThreadTs, nil, map[string]string{}, proposal.MentionContext(p.UserText, p.Reply, offer, p.PreviousReply),
		remediation.ProposeOptions{UserRequested: gate.ByUser, Thread: p.ThreadTs, Offer: offer})
}

func (f *Flow) propose(ctx context.Context, channel, thread string, incident *int64, labels map[string]string, rca string, o remediation.ProposeOptions) {
	ctx = logger.WithCorrelationID(ctx, thread)
	out, err := f.Remediation.Propose(ctx, incident, labels, rca, o)
	if err != nil {
		slog.ErrorContext(ctx, "[remediation] proposal flow failed", "incident", incident, "err", err)
		return
	}
	var perr error
	switch v := out.(type) {
	case nil:
		f.gate(ctx, thread, "null", "") // no write tools / no confident proposal / already active
	case remediation.Refused:
		perr = f.refused(ctx, channel, thread, v.Reason, rca, o.UserRequested)
	case remediation.Card:
		perr = f.postCard(ctx, channel, thread, v)
	}
	if perr != nil {
		slog.ErrorContext(ctx, "[remediation] proposal flow failed", "incident", incident, "err", perr)
	}
}

// refused posts a refusal only when a HUMAN asked for the change: then it is the answer to their request.
// When the MODEL proposed it (the alert path, an RCA, an [OFFER] nobody said yes to) the refusal is the gates
// overruling the model, and posting it put a paragraph about an image the model invented into every on-call
// thread (2026-09-29). It is logged and noted for the agent either way. The one exception: the RCA on screen
// tells a human to cordon or drain a control-plane node the gate just refused.
func (f *Flow) refused(ctx context.Context, channel, thread, reason, rca string, userRequested bool) error {
	if !userRequested {
		if note := gates.ControlPlaneCorrection(reason, rca); note != "" {
			f.gate(ctx, thread, "refused-corrected", jsstr.Truncate(reason, 200))
			if err := f.say(ctx, channel, thread, note); err != nil {
				return err
			}
			f.note(ctx, thread, "Remediation was REFUSED by the server: "+jsstr.Truncate(reason, 300)+" — the thread was told not to cordon or drain it; do not recommend that again.")
			return nil
		}
		slog.InfoContext(ctx, "[remediation] refusal not posted (the model's proposal, not a request): "+jsstr.Truncate(reason, 200))
		f.gate(ctx, thread, "refused-hidden", jsstr.Truncate(reason, 200))
		f.note(ctx, thread, "Remediation was REFUSED by the server: "+jsstr.Truncate(reason, 300)+" — do not promise an approval card for this action again; explain the refusal if asked.")
		return nil
	}
	f.gate(ctx, thread, "refused-posted", jsstr.Truncate(reason, 200))
	if err := f.say(ctx, channel, thread, ":denied: *Remediation not proposed* — "+jsstr.Truncate(reason, 500)); err != nil {
		return err
	}
	f.note(ctx, thread, "Remediation was REFUSED by the server: "+jsstr.Truncate(reason, 300)+" — do not promise an approval card for this action again; explain the refusal instead.")
	return nil
}

func (f *Flow) postCard(ctx context.Context, channel, thread string, c remediation.Card) error {
	var gitOps *blocks.GitOpsCardContext
	title := "🔧 Remediation needed"
	if c.GitOps != nil {
		gitOps = &blocks.GitOpsCardContext{Path: c.GitOps.Path, ValuesKey: c.GitOps.ValuesKey, Namespace: c.GitOps.HelmRelease.Namespace, Name: c.GitOps.HelmRelease.Name}
		title += " (GitOps PR)"
	}
	cl := ""
	if f.ThreadCluster != nil { // the approver sees which cluster the change acts on
		cl = f.ThreadCluster(ctx, thread)
	}
	p := c.Proposal
	ts, err := f.Poster.Post(ctx, slackx.Message{Channel: channel, ThreadTS: thread, Text: title + ": " + p.Summary + " — approve or reject",
		Blocks: blocks.RemediationCard(c.ID, blocks.CardProposal{Action: p.Action, Summary: p.Summary, Reason: p.Reason}, c.DryRunSummary, f.Approvers, gitOps, cl)})
	if err != nil {
		return err
	}
	// The message id is known here and nowhere else until somebody clicks: without it the expiry sweep can
	// close the row but not the card, which is the half a human sees.
	if ts != "" {
		f.Cards.RecordCard(ctx, c.ID, channel, ts, thread)
	}
	f.gate(ctx, thread, "posted", p.Summary)
	slog.InfoContext(ctx, "[remediation] approval card posted", "remediation", c.ID, "gitops", c.GitOps != nil)
	f.note(ctx, thread, "An approval card was posted for: "+p.Summary+". A human must click Approve — nothing has been executed yet.")
	return nil
}

func (f *Flow) say(ctx context.Context, channel, thread, text string) error {
	_, err := f.Poster.Post(ctx, slackx.Message{Channel: channel, ThreadTS: thread, Text: text})
	return err
}

func (f *Flow) note(ctx context.Context, thread, note string) {
	if f.Note != nil && thread != "" {
		f.Note(ctx, thread, note)
	}
}

func (f *Flow) gate(ctx context.Context, thread, outcome, detail string) {
	if f.Gates != nil {
		f.Gates.Gate(ctx, thread, "proposal", outcome, detail, nil)
	}
}

func (f *Flow) mayDecide(user string) bool {
	return people.MayDecide(user, f.Approvers)
}
