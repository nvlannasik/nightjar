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
	text := cardDetail(p, dryRunSummary, gitOps, mentions)
	if cluster != "" {
		text += "\n*Cluster: " + cluster + "*"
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

func cardDetail(p CardProposal, dry string, gitOps *GitOpsCardContext, mentions string) string {
	if gitOps != nil {
		// the dry-run summary is a unified diff: a ```diff block, and the target file and key named
		return "🔀 *Remediation needed (GitOps PR)* — " + p.Summary + "\n" +
			"*Why:* " + p.Reason + "\n" +
			"*HelmRelease:* `" + gitOps.Namespace + "/" + gitOps.Name + "` · *File:* `" + gitOps.Path + "` · *Key:* `" + gitOps.ValuesKey + "`\n" +
			"```diff\n" + jsstr.Cut16(dry, 2500) + "\n```" +
			"\n_Approve opens a PR; merge applies it (Flux syncs after merge)._" + mentions
	}
	head := "🔧 *Remediation needed* — " + p.Summary + "\n*Why:* " + p.Reason + "\n"
	if p.Action == "k8s_rollout_undo" { // a rollback's summary is multi-line
		return head + "*Dry-run:* ✅\n```\n" + jsstr.Cut16(dry, 1500) + "\n```" + mentions
	}
	return head + "*Dry-run:* ✅ `" + jsstr.Cut16(dry, 400) + "`" + mentions
}

func cardButton(actionID, style, label, value string) Block {
	return Block{{"type", "button"}, {"action_id", actionID}, {"style", style},
		{"text", Block{{"type", "plain_text"}, {"text", label}, {"emoji", true}}}, {"value", value}}
}

// RemediationStatus is remediationStatusBlocks: what replaces the card once somebody decided.
func RemediationStatus(text string) []Block {
	return []Block{{{"type", "section"}, {"text", Block{{"type", "mrkdwn"}, {"text", text}}}}}
}
