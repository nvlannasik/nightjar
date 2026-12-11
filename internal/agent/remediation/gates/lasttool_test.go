package gates

import (
	"testing"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

func use(id, name string) wire.Message {
	return wire.Message{Role: "assistant", Content: wire.Content{Blocks: []wire.ContentBlock{{Type: "tool_use", ID: id, Name: name}}}}
}

func result(id, content string) wire.Message {
	return wire.Message{Role: "user", Content: wire.Content{Blocks: []wire.ContentBlock{{Type: "tool_result", ToolUseID: id, Content: content}}}}
}

func TestLastToolResultIsPairedByID(t *testing.T) {
	h := []wire.Message{
		{Role: "user", Content: wire.Content{Text: "jelasin cluster ini"}},
		use("a", "k8s_cluster_inventory"), result("a", "first"),
		use("b", "k8s_list_pods"), result("b", "pods"),
		use("c", "k8s_cluster_inventory"), result("c", "second"),
		{Role: "assistant", Content: wire.Content{Text: "answer"}},
	}
	if got := LastToolResult(h, "k8s_cluster_inventory"); got != "second" {
		t.Fatal(got)
	}
	if got := LastToolResult(h, "k8s_list_pods"); got != "pods" {
		t.Fatal(got)
	}
}

func TestLastToolResultNoneIsEmpty(t *testing.T) {
	if LastToolResult([]wire.Message{use("b", "k8s_list_pods"), result("b", "pods")}, "k8s_cluster_inventory") != "" || LastToolResult(nil, "x") != "" {
		t.Fatal("expected none")
	}
}
