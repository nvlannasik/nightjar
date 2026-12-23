package api

import (
	"strings"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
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

// messageOf is one stored message as the page reads it. The role is TS who(): an assistant turn is the agent, and
// a user turn that holds nothing but tool results is the tool talking, not the person.
func messageOf(m llm.Message) gen.ThreadMessage {
	out := gen.ThreadMessage{Role: gen.ThreadMessageRoleUser, Texts: []string{}, Calls: []gen.ThreadCall{}, Results: []gen.ThreadResult{}, Other: []string{}}
	if m.Role == "assistant" {
		out.Role = gen.ThreadMessageRoleAgent
	}
	if m.Content.Blocks == nil {
		out.Texts = append(out.Texts, m.Content.Text)
		return out
	}
	onlyResults := len(m.Content.Blocks) > 0
	for _, b := range m.Content.Blocks {
		onlyResults = onlyResults && b.Type == "tool_result"
		switch b.Type {
		case "text":
			out.Texts = append(out.Texts, b.Text)
		case "tool_use":
			out.Calls = append(out.Calls, gen.ThreadCall{Name: b.Name, Input: cutChars(inputJSON(b.Input), maxInputChars)})
		case "tool_result":
			first, _, _ := strings.Cut(b.Content, "\n")
			out.Results = append(out.Results, gen.ThreadResult{Size: utf8.RuneCountInString(b.Content),
				FirstLine: cutChars(strings.TrimSuffix(first, "\r"), maxFirstLineChars)})
		default:
			out.Other = append(out.Other, b.Type)
		}
	}
	if onlyResults && m.Role != "assistant" {
		out.Role = gen.ThreadMessageRoleTool
	}
	return out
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
