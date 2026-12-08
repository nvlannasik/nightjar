package memory

import (
	"fmt"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/llm"
)

func text(s string) llm.Message { return llm.Message{Role: "user", Content: llm.Content{Text: s}} }
func toolUse(id string) llm.Message {
	return llm.Message{Role: "assistant", Content: llm.Content{Blocks: []llm.ContentBlock{{Type: "tool_use", ID: id, Name: "k8s_list_pods"}}}}
}
func toolResult(id string) llm.Message {
	return llm.Message{Role: "user", Content: llm.Content{Blocks: []llm.ContentBlock{{Type: "tool_result", ToolUseID: id, Content: "ok"}}}}
}

// investigation: the issue, n rounds of (tool_use, tool_result), then a final text.
func investigation(n int) []llm.Message {
	m := []llm.Message{text("payment pods are OOMKilled")}
	for i := range n {
		id := fmt.Sprintf("call-%d", i)
		m = append(m, toolUse(id), toolResult(id))
	}
	return append(m, llm.Message{Role: "assistant", Content: llm.Content{Blocks: []llm.ContentBlock{{Type: "text", Text: "RCA done"}}}})
}

// assertPairing fails on a tool_result whose tool_use is not earlier in msgs (an Anthropic 400).
func assertPairing(t *testing.T, msgs []llm.Message) {
	t.Helper()
	seen := map[string]bool{}
	for _, m := range msgs {
		for _, b := range m.Content.Blocks {
			if b.Type == "tool_use" {
				seen[b.ID] = true
			}
			if b.Type == "tool_result" && !seen[b.ToolUseID] {
				t.Fatalf("orphaned tool_result %s: its tool_use was trimmed away", b.ToolUseID)
			}
		}
	}
}

func TestTrimUnderCapUntouched(t *testing.T) {
	m := investigation(1)
	if got := TrimToWindow(m, 40); len(got) != len(m) {
		t.Fatalf("len %d, want %d", len(got), len(m))
	}
}

func TestTrimKeepsIssueAtIndexZero(t *testing.T) {
	m := investigation(20)
	if got := TrimToWindow(m, 6); got[0].Content.Text != m[0].Content.Text {
		t.Fatal("original issue dropped")
	}
}

func TestTrimNeverOrphansToolResultAtBoundary(t *testing.T) {
	// len 8: cap 5 makes the naive slice start on a tool_result whose tool_use is gone.
	got := TrimToWindow(investigation(3), 5)
	assertPairing(t, got)
	if got[1].Content.Blocks[0].Type != "tool_use" {
		t.Fatalf("boundary should land on the assistant turn, got %s", got[1].Content.Blocks[0].Type)
	}
}

func TestTrimKeepsPairs(t *testing.T) {
	m := investigation(15)
	for cap := 2; cap <= len(m); cap++ {
		got := TrimToWindow(m, cap)
		assertPairing(t, got)
		if len(got) > cap {
			t.Fatalf("cap %d: len %d", cap, len(got))
		}
		if got[0].Content.Text != m[0].Content.Text {
			t.Fatalf("cap %d: issue not pinned", cap)
		}
	}
}

func TestTrimTinyCapDoesNotPanic(t *testing.T) {
	for cap := range 2 {
		if got := TrimToWindow(investigation(3), cap); len(got) == 0 {
			t.Fatalf("cap %d: empty", cap)
		}
	}
}
