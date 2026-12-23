package api

import (
	"strings"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/redact"
	"github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/response"
)

// What of a conversation leaves the agent (F1). A tool result is raw cluster output, so it goes as its size and
// the start of its first line; a call's input as the start of its JSON. The cut is here, not in the page.
const (
	maxInputChars     = 300
	maxFirstLineChars = 160
)

// cutChars is s in at most n characters, ending in an ellipsis when it was cut.
func cutChars(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// messageOf is one stored message as the page reads it. The role says who wrote it: an assistant turn is the
// agent; a user turn that carries any tool result is the tool talking (the loop adds the evidence stamp, and
// maybe a notice, to the same message), the store's own rule; a note or a gate notice written by the code around
// the model is the harness; anything else is the person.
func messageOf(m llm.Message) gen.ThreadMessage {
	out := gen.ThreadMessage{Role: gen.ThreadMessageRoleUser, Texts: []string{}, Calls: []gen.ThreadCall{}, Results: []gen.ThreadResult{}, Other: []string{}}
	switch {
	case m.Role == "assistant":
		out.Role = gen.ThreadMessageRoleAgent
		if m.Content.Blocks == nil && strings.HasPrefix(m.Content.Text, llm.SystemNotePrefix) {
			out.Role = gen.ThreadMessageRoleHarness
			noteOf(&out, m.Content.Text)
			return out
		}
	case memory.CarriesToolResult(m):
		out.Role = gen.ThreadMessageRoleTool
	case m.Content.Blocks == nil && loop.IsNotice(m.Content.Text):
		out.Role = gen.ThreadMessageRoleHarness
	}
	if m.Content.Blocks == nil {
		out.Texts = append(out.Texts, m.Content.Text)
		return out
	}
	for _, b := range m.Content.Blocks {
		switch b.Type {
		case "text":
			out.Texts = append(out.Texts, b.Text)
		case "tool_use":
			out.Calls = append(out.Calls, gen.ThreadCall{Name: b.Name, Input: cutChars(inputJSON(b.Input), maxInputChars)})
		case "tool_result":
			out.Results = append(out.Results, resultOf(b.Content, b.Content))
		default:
			out.Other = append(out.Other, b.Type)
		}
	}
	return out
}

// resultOf is a tool result as its size and first line; shown is what the line is taken from.
func resultOf(full, shown string) gen.ThreadResult {
	first, _, _ := strings.Cut(shown, "\n")
	return gen.ThreadResult{Size: utf8.RuneCountInString(full), FirstLine: cutChars(strings.TrimSuffix(first, "\r"), maxFirstLineChars)}
}

// noteOf splits a system note. What follows its first "\n`" is a write tool's raw result in backticks (the
// execution path quotes up to 400 characters of it): it is a result like any other, never text, and when it
// holds a delete's backup manifest not even its first line leaves. URLs are redacted, as a failed call's error
// can name one that carries a token.
func noteOf(out *gen.ThreadMessage, note string) {
	before, quoted, found := strings.Cut(note, "\n`")
	out.Texts = append(out.Texts, redact.URLs(before))
	if !found {
		return
	}
	quoted = strings.TrimSuffix(quoted, "`")
	r := resultOf(quoted, redact.URLs(quoted))
	if strings.Contains(quoted, "backupManifest") {
		r.FirstLine = ""
	}
	out.Results = append(out.Results, r)
}

func inputJSON(in map[string]any) string {
	if in == nil {
		return "{}"
	}
	b, err := response.Marshal(in)
	if err != nil {
		return "{}"
	}
	return string(b)
}
