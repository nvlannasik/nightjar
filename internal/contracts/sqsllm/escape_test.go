package sqsllm_test

import (
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsllm"
	"github.com/nvlannasik/nightjar/pkg/response"
)

func TestEscapeKeepsHTMLCharsVerbatim(t *testing.T) {
	const q = "rate(x[5m]) > 0 && y < 1"
	for name, c := range map[string]sqsllm.Content{
		"string": {Text: q},
		"blocks": {Blocks: []sqsllm.ContentBlock{{Type: "tool_result", ToolUseID: "c", Content: q}}},
	} {
		b, err := response.Marshal(sqsllm.Message{Role: "user", Content: c})
		if err != nil || !strings.Contains(string(b), q) {
			t.Errorf("%s: %s %v", name, b, err)
		}
	}
}

func TestInputAlwaysOnToolUse(t *testing.T) {
	tu, _ := response.Marshal(sqsllm.ContentBlock{Type: "tool_use", ID: "c1", Name: "n"})
	if string(tu) != `{"type":"tool_use","id":"c1","name":"n","input":{}}` {
		t.Errorf("tool_use: %s", tu)
	}
	tx, _ := response.Marshal(sqsllm.ContentBlock{Type: "text", Text: "t", Input: map[string]any{}})
	if string(tx) != `{"type":"text","text":"t"}` {
		t.Errorf("text: %s", tx)
	}
}
