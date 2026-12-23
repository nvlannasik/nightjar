package loop

import (
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/prompts"
)

// Every text a gate can append as a user message (the seven g.notice call sites) is recognised as the
// harness's, and no turn a person's message makes is.
func TestIsNoticeKnowsEveryGateNoticeAndNoPersonsTurn(t *testing.T) {
	gate := map[string]string{
		"alert in scope":     AlertInScopeNotice,
		"no evidence":        NoEvidenceNotice,
		"fabricated":         FabricatedEvidenceNotice,
		"log gap":            LogGapNotice,
		"image gap":          ImageGapNotice,
		"rca gap":            guards.RcaGapNotice([]string{"Root Cause", "Confidence"}),
		"ungrounded":         UngroundedNotice([]string{"pod-a", "pod-b"}),
		"unsafe advice":      guards.UnsafeAdviceNotice([]guards.Violation{{Rule: "restart-etcd", Line: "restart etcd", Why: "it has quorum"}}),
		"ungrounded, single": UngroundedNotice([]string{"only"}),
	}
	for name, text := range gate {
		if !IsNotice(text) {
			t.Errorf("%s: not recognised: %.40q", name, text)
		}
	}
	tc := prompts.TimeContext(time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC))
	marker := prompts.MentionMarker("why is it down?", nil)
	followUp := "[FOLLOW-UP — conversation mode, do NOT use RCA format.]\n[USER MESSAGE — x]\nwhy"
	for name, text := range map[string]string{
		"first turn":  tc + "\n\n" + marker,
		"follow-up":   tc + "\n\n" + followUp,
		"bare":        "[USER MESSAGE — x]\nwhy",
		"plain words": "the pod keeps restarting",
		"empty":       "",
		"in the body": tc + "\n\n" + NoEvidenceNotice,
	} {
		if IsNotice(text) {
			t.Errorf("%s is a person's turn", name)
		}
	}
}
