package loop

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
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
		"tool budget":        ToolBudgetNotice,
		"iteration ceiling":  IterationCeilingNotice,
		"time budget":        TimeBudgetNotice,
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

// Not a user message of a thread: a delegate's own run, and a prefix of a tool's result.
var notThreadNotices = map[string]bool{"DelegateBudgetNotice": true, "RepeatNotice": true}

// A notice constant added to notices.go must be tested here: the constants are read from the source, so a new
// one that this test does not name fails it.
func TestEveryNoticeConstantIsRecognisedOrExplained(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "notices.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]string{
		"ToolBudgetNotice": ToolBudgetNotice, "IterationCeilingNotice": IterationCeilingNotice, "TimeBudgetNotice": TimeBudgetNotice,
		"NoEvidenceNotice": NoEvidenceNotice, "AlertInScopeNotice": AlertInScopeNotice, "FabricatedEvidenceNotice": FabricatedEvidenceNotice,
		"LogGapNotice": LogGapNotice, "ImageGapNotice": ImageGapNotice,
	}
	n := 0
	ast.Inspect(f, func(x ast.Node) bool {
		vs, ok := x.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for _, id := range vs.Names {
			if !strings.HasSuffix(id.Name, "Notice") {
				continue
			}
			n++
			if text, ok := known[id.Name]; ok {
				if !IsNotice(text) {
					t.Errorf("%s is not recognised by IsNotice: add its head to noticeHeads", id.Name)
				}
			} else if !notThreadNotices[id.Name] {
				t.Errorf("%s is a notice constant this test does not know: test it and add its head, or say why it is not a thread's message", id.Name)
			}
		}
		return true
	})
	if n == 0 {
		t.Fatal("no notice constant found in notices.go")
	}
}
