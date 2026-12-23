package people

import (
	"slices"

	"github.com/nvlannasik/nightjar/internal/agent/config"
)

// The access rules of the Slack handlers, in one place: the handlers call these, and so does the People page,
// so the page cannot describe a policy the agent is not running.

// ApproversOf is SLACK_APPROVER_USERS, falling back to SLACK_ONCALL_USERS: the list the buttons enforce and the
// card mentions. Empty means anyone may decide.
func ApproversOf(approvers, oncall []string) []string {
	if len(approvers) > 0 {
		return approvers
	}
	return oncall
}

// Mentioners is who may mention the agent: allowed, on-call and approvers together once SLACK_ALLOWED_USERS is
// set, so the people the agent pages are never locked out of answering it. restricted is false for an empty
// allow list, which admits everyone.
func Mentioners(allowed, oncall, approvers []string) (who []string, restricted bool) {
	if len(allowed) == 0 {
		return nil, false
	}
	for _, list := range [][]string{allowed, oncall, approvers} {
		for _, u := range list {
			if !slices.Contains(who, u) {
				who = append(who, u)
			}
		}
	}
	return who, true
}

// MayUse is SLACK_ALLOWED_USERS (TS slackUserAllowed). "" is a user the event did not name.
func MayUse(user string, allowed, oncall, approvers []string) bool {
	who, restricted := Mentioners(allowed, oncall, approvers)
	return !restricted || (user != "" && slices.Contains(who, user))
}

// Rule is one permission: whether it is open to everyone, how many people hold it, and which variable closes it.
type Rule struct {
	Open      bool
	Count     int
	ViaOnCall bool
	Setting   string
}

// Policy is who may approve a card, who may mention the agent, and who is paged on a low-confidence RCA.
type Policy struct{ Approve, Mention, Paged Rule }

// PolicyOf is the policy the Slack handlers enforce for this configuration.
func PolicyOf(s config.Slack) Policy {
	approvers := ApproversOf(s.ApproverUsers, s.OncallUsers)
	who, restricted := Mentioners(s.AllowedUsers, s.OncallUsers, s.ApproverUsers)
	return Policy{
		Approve: Rule{Open: len(approvers) == 0, Count: len(approvers), ViaOnCall: len(s.ApproverUsers) == 0 && len(approvers) > 0, Setting: "SLACK_APPROVER_USERS"},
		Mention: Rule{Open: !restricted, Count: len(who), Setting: "SLACK_ALLOWED_USERS"},
		Paged:   Rule{Open: len(s.OncallUsers) == 0, Count: len(s.OncallUsers), Setting: "SLACK_ONCALL_USERS"},
	}
}
