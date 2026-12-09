package llm

import (
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"regexp"
	"strings"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// SerializedBlocks matches a model echoing our own content-block JSON back as prose: its tool-call
// channel is dead (our translation regressed, or the backend has no tool-call parser). Exported so
// the agent's final-answer check uses the same detector.
var SerializedBlocks = regexp.MustCompile(`^[` + ws + `]*\[[` + ws + `]*\{[` + ws + `]*"type"[` + ws + `]*:[` + ws + `]*"(text|tool_use)"`)

// TextToolCalls (exported for the answer gates): the calls the model meant to make, written as an OpenAI-style `{"tool_calls":[…]}`
// object in its text, optionally fenced. Anchored, so prose that mentions tool_calls is left alone.
var TextToolCalls = regexp.MustCompile("^[" + ws + "]*(?:```(?:json)?[" + ws + "]*)?\\{[" + ws + "]*\"tool_calls\"[" + ws + "]*:[" + ws + "]*\\[")

// echoedStamp: our `[EVIDENCE READ AT] <iso> (unix N)` stamp copied back as the whole answer.
var echoedStamp = regexp.MustCompile(`^[` + ws + `]*\[EVIDENCE READ AT\][^\n]*[` + ws + `]*$`)

var decoration = regexp.MustCompile("^[" + ws + "`'\"*_(\\[]+|[" + ws + "`'\"*_.,:;!?)\\]]+$")

// NamesToolOnly (exported for the answer gates): the whole text, minus decoration, is a registered tool name. No answer to any
// question is that string; a sentence that merely mentions a tool is left alone.
func NamesToolOnly(text string, tools []wire.ToolDefinition) bool {
	bare := strings.ToLower(decoration.ReplaceAllString(text, ""))
	if bare == "" {
		return false
	}
	for _, t := range tools {
		if strings.ToLower(t.Name) == bare {
			return true
		}
	}
	return false
}

type answerFailure struct {
	reason          string
	toolChannelDead bool
}

func textOf(blocks []wire.ContentBlock) string {
	var sb strings.Builder
	for _, b := range blocks {
		if b.Type == "text" {
			sb.WriteString(b.Text)
		}
	}
	return jsstr.Trim(sb.String())
}

// failureOf finds only deterministically detectable failures; a weak-but-valid answer is not one.
// A tool round legitimately carries no text.
func failureOf(res wire.Response, tools []wire.ToolDefinition) *answerFailure {
	if res.StopReason == "tool_use" {
		return nil
	}
	text := textOf(res.Content)
	switch {
	case text == "":
		return &answerFailure{reason: "empty response (stop=" + res.StopReason + ")"}
	case SerializedBlocks.MatchString(text):
		return &answerFailure{"serialized content blocks", true}
	case TextToolCalls.MatchString(text):
		return &answerFailure{"tool calls written out as text", true}
	case echoedStamp.MatchString(text):
		return &answerFailure{reason: "answered with the evidence stamp instead of an answer"}
	case NamesToolOnly(text, tools):
		return &answerFailure{"answered with a tool name instead of calling it (" + text + ")", true}
	}
	return nil
}
