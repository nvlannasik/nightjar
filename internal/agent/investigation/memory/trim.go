package memory

import "github.com/nvlannasik/nightjar/pkg/llm"

// carriesToolResult: a user message holding tool_result blocks is valid only while the assistant
// message with the matching tool_use is still earlier in the array.
func carriesToolResult(m llm.Message) bool {
	if m.Role != "user" {
		return false
	}
	for _, b := range m.Content.Blocks {
		if b.Type == "tool_result" {
			return true
		}
	}
	return false
}

// TrimToWindow keeps the first message (the original issue) plus the most recent ones, at most
// max in total, and never starts the tail on a tool_result: that would orphan it from its
// tool_use, which Anthropic rejects with a 400. Port of the TS trimToWindow (agent/context),
// the single function both the storage cap here and the context assembler (3c) use.
func TrimToWindow(msgs []llm.Message, limit int) []llm.Message {
	if len(msgs) <= limit {
		return msgs
	}
	start := min(max(len(msgs)-(limit-1), 1), len(msgs))
	for start < len(msgs) && carriesToolResult(msgs[start]) {
		start++
	}
	return append([]llm.Message{msgs[0]}, msgs[start:]...)
}
