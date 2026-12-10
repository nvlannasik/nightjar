package loop

import (
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// LogTools are the tools whose RESULT is log lines. The log-gap gate is a prompt rule that did not
// hold, moved into code: "did we CALL a log tool" is not the test (a filtered Loki query that returned
// nothing was reported as "no errors"), whether any log tool RETURNED anything is.
var LogTools = []string{"k8s_get_pod_logs", "loki_query", "loki_query_range"}

func isLogTool(name string) bool {
	for _, t := range LogTools {
		if t == name {
			return true
		}
	}
	return false
}

// LogResultMinChars is a length threshold, not a parse: an empty Loki answer used to be ~35
// characters and a `previous: true` fetch of a dead container is hundreds. (UTF-16 units.)
const LogResultMinChars = 200

var (
	// noLogLinesRE is the cross-repo contract with the mcp-server's explained-empty Loki answer
	// (internal/contracts/tools LokiEmpty). That answer runs to 350-500 characters while holding no
	// line, so by length alone it would count as log lines. A regex rather than a parse, because the
	// injection frame can append text after the JSON.
	noLogLinesRE = regexp.MustCompile(`"noLogLines"` + sp + `*:` + sp + `*true`)
	// toolErrorRE: an error is not a log, and both ways a failed call reaches here open with a marker.
	toolErrorRE = regexp.MustCompile(`^` + sp + `*(?:Error:|MCP error\b)`)
	// repeatPrefixRE: a memoised result arrives behind RepeatNotice, which is OUR sentence; the
	// result is measured, never the notice.
	repeatPrefixRE = regexp.MustCompile(`^\[repeat call\][^\n]*\n\n`)
)

// ReturnedLogLines reports whether a log tool's result actually carried log lines.
func ReturnedLogLines(content string) bool {
	result := repeatPrefixRE.ReplaceAllString(content, "")
	return jsstr.Len16(result) >= LogResultMinChars && !noLogLinesRE.MatchString(result) && !toolErrorRE.MatchString(result)
}

// MemoSawLogLines reports whether any log call in a delegate's tool memo returned lines: how a
// delegate's evidence reaches its parent's log-gap gate (the parent only ever saw its own calls).
// The memo holds raw results, keyed `name\x00…` by ToolCallKey; a failed call is not evidence.
func MemoSawLogLines(memo map[string]MemoResult) bool {
	for key, r := range memo {
		name, _, _ := strings.Cut(key, "\x00")
		if !isLogTool(name) {
			continue
		}
		if text, err := r.Result(); err == nil && ReturnedLogLines(text) {
			return true
		}
	}
	return false
}

// HeldBy says WHICH gate is holding an answer from before its nudge. "tools" asked the model to go
// and FETCH something, so an extra round with no tool calls learned nothing and the earlier answer
// stands; "rca" is the completeness gate, whose successful round has no tool calls by design.
type HeldBy string

// The hold-slot values.
const (
	HeldByNone  HeldBy = ""
	HeldByTools HeldBy = "tools"
	HeldByRCA   HeldBy = "rca"
)

// NudgeState is what NudgeLostRca reads.
type NudgeState struct {
	Mode          RunMode
	HeldBy        HeldBy
	Before, After string
}

// NudgeLostRca: did the round a nudge bought turn a finished RCA into something that is not one? The
// retry REPLACES the answer it interrupted (live 2026-09-29: "Here are the last 10 log lines… as
// requested" replaced a complete RCA). Not for the zero-evidence nudge (HeldByNone): the answer that
// one interrupted had no evidence behind it.
func NudgeLostRca(s NudgeState) bool {
	return s.Mode == ModeAlert && s.HeldBy != HeldByNone && rcatext.IsRCAResponse(s.Before) && !rcatext.IsRCAResponse(s.After)
}

// DemandsLogs reports whether any loaded playbook names a log tool, read from the body so a new
// playbook gets this free. A shape skill never counts: it names a log tool as an example and rides
// every alert, which once made every alert "demand logs", including a Pending pod that never
// started a container.
func DemandsLogs(loaded []*skills.Skill) bool {
	for _, s := range loaded {
		if s.IsShape() {
			continue
		}
		for _, t := range LogTools {
			if strings.Contains(s.Body, t) {
				return true
			}
		}
	}
	return false
}

// LogGapState is what LogGapAction reads.
type LogGapState struct {
	Mode RunMode
	// DemandsLogs is DemandsLogs(skills) for the playbooks this run is carrying.
	DemandsLogs   bool
	SawLogLines   bool
	Nudged        bool
	ToolsDisabled bool
	ToolRounds    int
	// ToolRoundsAtNudge is toolRounds when the nudge fired; -1 while it has not.
	ToolRoundsAtNudge int
	HeldBy            HeldBy
}

// LogGapActionKind is what to do with an answer the model just finished writing.
type LogGapActionKind string

// The three outcomes.
const (
	LogGapAnswer  LogGapActionKind = "answer"
	LogGapNudge   LogGapActionKind = "nudge"
	LogGapRestore LogGapActionKind = "restore"
)

// LogGapAction decides, from the log-gap gate's point of view, what to do with a finished answer.
// restore: a TOOL-SEEKING nudge's extra round ran no tools, so it learned nothing and cannot have
// improved on the answer it displaced (2026-09-15: a correct "no anomalies" was replaced twice by
// the scope-refusal boilerplate). The RCA gate's rewrite must not be restored away (2026-09-25).
// nudge is alert-mode only: demandsLogs reads playbooks the THREAD carries, which on a mention are
// older than the question.
func LogGapAction(s LogGapState) LogGapActionKind {
	if s.HeldBy == HeldByTools && s.ToolRounds == s.ToolRoundsAtNudge {
		return LogGapRestore
	}
	if s.Mode == ModeAlert && s.DemandsLogs && !s.SawLogLines && !s.Nudged && !s.ToolsDisabled && s.ToolRounds > 0 {
		return LogGapNudge
	}
	return LogGapAnswer
}
