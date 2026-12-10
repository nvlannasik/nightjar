package feedback

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
)

// The two button action ids on the resolve message.
const (
	RCAConfirm = "rca_confirm"
	RCACorrect = "rca_correct"
)

// ResolvedBlocks is the resolve message with its two buttons, or nil when there is no incident id
// (0) or no stored root cause to confirm.
func ResolvedBlocks(text string, incidentID int64, hasRootCause bool) []blocks.Block {
	if incidentID == 0 || !hasRootCause {
		return nil
	}
	value := fmt.Sprint(incidentID)
	return []blocks.Block{
		{{Key: "type", Val: "section"}, {Key: "text", Val: blocks.Block{{Key: "type", Val: "mrkdwn"}, {Key: "text", Val: text}}}},
		{{Key: "type", Val: "actions"}, {Key: "block_id", Val: "rca-feedback"}, {Key: "elements", Val: []blocks.Block{
			{{Key: "type", Val: "button"}, {Key: "action_id", Val: RCAConfirm}, {Key: "style", Val: "primary"}, {Key: "value", Val: value},
				{Key: "text", Val: label("✅ RCA was right")}},
			{{Key: "type", Val: "button"}, {Key: "action_id", Val: RCACorrect}, {Key: "value", Val: value},
				{Key: "text", Val: label("✏️ It was something else")}},
		}}},
	}
}

func label(s string) blocks.Block {
	return blocks.Block{{Key: "type", Val: "plain_text"}, {Key: "text", Val: s}, {Key: "emoji", Val: true}}
}

// AnsweredBlocks is the same message after a click: the buttons give way to a line saying who
// answered what.
func AnsweredBlocks(text string, confirmed bool, user string) []blocks.Block {
	line := fmt.Sprintf("✏️ <@%s> says the cause was something else — waiting for it in this thread.", user)
	if confirmed {
		line = fmt.Sprintf("✅ <@%s> confirmed the RCA's root cause — remembered as human-confirmed for the next time this fires.", user)
	}
	return []blocks.Block{
		{{Key: "type", Val: "section"}, {Key: "text", Val: blocks.Block{{Key: "type", Val: "mrkdwn"}, {Key: "text", Val: text}}}},
		{{Key: "type", Val: "context"}, {Key: "elements", Val: []blocks.Block{{{Key: "type", Val: "mrkdwn"}, {Key: "text", Val: line}}}}},
	}
}

// AutoPostmortem is the D2 trigger: a resolved incident with a stored id and an assessed severity on
// POSTMORTEM_AUTO_SEVERITIES (lower-case) gets its postmortem draft now. severity "" is unassessed.
func AutoPostmortem(incidentID int64, severity string, autoSeverities []string) (string, bool) {
	sev := strings.ToLower(severity)
	if incidentID == 0 || sev == "" {
		return "", false
	}
	return sev, slices.Contains(autoSeverities, sev)
}
