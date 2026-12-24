package remediation

import "strings"

// dashboardPrefix starts what approved_by holds for a decision made on the dashboard. A Slack user id is
// capital letters and digits, and a username has no colon, so the two cannot meet.
const dashboardPrefix = "dashboard:"

// DashboardUser is approved_by for a decision made on the dashboard by this account.
func DashboardUser(username string) string { return dashboardPrefix + username }

// DashboardName is the username in an approved_by that a dashboard decision wrote; ok is false for a Slack id.
func DashboardName(by string) (name string, ok bool) {
	name, ok = strings.CutPrefix(by, dashboardPrefix)
	return name, ok && name != ""
}

// Mention is how a text names whoever decided: a Slack mention for a Slack id, the account name for a
// dashboard decision (a "<@dashboard:alice>" would be a dead mention in the thread).
func Mention(by string) string {
	if name, ok := DashboardName(by); ok {
		return name + ", on the dashboard"
	}
	return "<@" + by + ">"
}
