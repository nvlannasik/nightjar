package blocks

import (
	"strconv"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Action ids of the approval card's buttons; the value is the remediations row id.
const (
	ApproveRemediation = "approve_remediation"
	RejectRemediation  = "reject_remediation"
)

// CardProposal is the part of a proposal the card reads. It is not gates.Proposal: gates imports this
// package, so the card cannot import gates back.
type CardProposal struct{ Action, Summary, Reason string }

// GitOpsCardContext is the file and key a GitOps PR changes, and the HelmRelease it belongs to.
type GitOpsCardContext struct{ Path, ValuesKey, Namespace, Name string }

// RemediationCard is buildRemediationCard: the approval card. The row flip in the store is the real
// idempotency guard, the card is UI. cluster is the multi-cluster line above the buttons ("" = none).
func RemediationCard(id int64, p CardProposal, dryRunSummary string, approvers []string, gitOps *GitOpsCardContext, cluster string) []Block {
	// <@Uxx> in a section triggers a real Slack notification for each approver
	mentions := ""
	if len(approvers) > 0 {
		at := make([]string, len(approvers))
		for i, u := range approvers {
			at[i] = "<@" + u + ">"
		}
		mentions = "\n*Approval needed from:* " + strings.Join(at, " ")
	}
	tail := ""
	if cluster != "" {
		tail = "\n*Cluster: " + cluster + "*"
	}
	limit := dryRunCap(p, gitOps)
	text := cardDetail(p, dryRunSummary, gitOps, mentions, limit) + tail
	// Past Slack's 3000 a section fails the whole post with invalid_blocks and there is no card (TS does;
	// Go only): the dry-run gives way, by what is over. A card under the limit is unchanged.
	if over := jsstr.Len16(text) - slackSectionLimit; over > 0 {
		limit = max(0, jsstr.Len16(jsstr.Cut16(dryRunSummary, limit))-over)
		text = jsstr.Cut16(cardDetail(p, dryRunSummary, gitOps, mentions, limit)+tail, slackSectionLimit) // a summary and reason over it alone
	}
	val := strconv.FormatInt(id, 10)
	return []Block{
		{{"type", "section"}, {"text", Block{{"type", "mrkdwn"}, {"text", text}}}},
		{{"type", "actions"}, {"elements", []Block{
			cardButton(ApproveRemediation, "primary", "✅ Approve", val),
			cardButton(RejectRemediation, "danger", "🚫 Reject", val),
		}}},
		{{"type", "context"}, {"elements", []Block{{{"type", "mrkdwn"}, {"text", "Expires in 15 minutes · nothing runs without approval"}}}}},
	}
}

// slackSectionLimit is the most a section's text may hold (sectionMax splits under it).
const slackSectionLimit = 3000

// dryRunCap is how much of the dry-run summary a card shows (TS's slices).
func dryRunCap(p CardProposal, gitOps *GitOpsCardContext) int {
	switch {
	case gitOps != nil:
		return 2500
	case p.Action == "k8s_rollout_undo":
		return 1500
	}
	return 400
}

func cardDetail(p CardProposal, dry string, gitOps *GitOpsCardContext, mentions string, limit int) string {
	if gitOps != nil {
		// the dry-run summary is a unified diff: a ```diff block, and the target file and key named
		return "🔀 *Remediation needed (GitOps PR)* — " + p.Summary + "\n" +
			"*Why:* " + p.Reason + "\n" +
			"*HelmRelease:* `" + gitOps.Namespace + "/" + gitOps.Name + "` · *File:* `" + gitOps.Path + "` · *Key:* `" + gitOps.ValuesKey + "`\n" +
			"```diff\n" + jsstr.Cut16(dry, limit) + "\n```" +
			"\n_Approve opens a PR; merge applies it (Flux syncs after merge)._" + mentions
	}
	head := "🔧 *Remediation needed* — " + p.Summary + "\n*Why:* " + p.Reason + "\n"
	if p.Action == "k8s_rollout_undo" { // a rollback's summary is multi-line
		return head + "*Dry-run:* ✅\n```\n" + jsstr.Cut16(dry, limit) + "\n```" + mentions
	}
	return head + "*Dry-run:* ✅ `" + jsstr.Cut16(dry, limit) + "`" + mentions
}

func cardButton(actionID, style, label, value string) Block {
	return Block{{"type", "button"}, {"action_id", actionID}, {"style", style},
		{"text", Block{{"type", "plain_text"}, {"text", label}, {"emoji", true}}}, {"value", value}}
}

// RemediationStatus is remediationStatusBlocks: what replaces the card once somebody decided.
func RemediationStatus(text string) []Block {
	return []Block{{{"type", "section"}, {"text", Block{{"type", "mrkdwn"}, {"text", text}}}}}
}
