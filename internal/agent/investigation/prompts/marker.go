package prompts

// ThreadAlert is the alert a thread was opened for; Namespace is empty when the alert had none.
type ThreadAlert struct {
	Alertname string
	Namespace string
}

// MentionMarker is the per-message marker for a Slack mention: conversation mode by default, the
// scope rule, and — on an alert thread — the incident restated next to the question. It anchors
// rather than forbids; the loop's namespace lock is the one that blocks.
func MentionMarker(text string, alert *ThreadAlert) string {
	anchor := ""
	if alert != nil {
		anchor = " This thread is about the " + alert.Alertname + " incident"
		if alert.Namespace != "" {
			anchor += " in namespace `" + alert.Namespace + "`"
		}
		anchor += "; keep that the subject. Looking outside it is allowed only when a tool result you have " +
			"already read points there, and then say which one did."
	}
	return "[USER MESSAGE — conversation mode by default: answer directly in Slack mrkdwn. " +
		"Do NOT use the RCA incident format unless this message explicitly asks to investigate an incident. " +
		"If this is not about this cluster's workloads, observability data, incidents or deploys, decline in one line " +
		"per Scope of Work and answer nothing else — do not debug or explain code." + anchor + "]\n" + text
}
