package guards

import (
	"reflect"
	"sort"
	"testing"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

func call(name string, input map[string]any) wire.ContentBlock {
	return wire.ContentBlock{Type: "tool_use", ID: "id-" + name, Name: name, Input: input}
}

func keys(m map[string]struct{}) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestFirstRoundDefinesTheNamespaceScope(t *testing.T) {
	scope := NamespacesOf([]wire.ContentBlock{call("k8s_list_pods", map[string]any{"namespace": "nginx-ingress"}), call("alertmanager_get_alerts", map[string]any{})})
	if got := keys(scope); !reflect.DeepEqual(got, []string{"nginx-ingress"}) {
		t.Errorf("%v", got)
	}
}

func TestDriftingIntoAnotherNamespaceIsFlagged(t *testing.T) {
	scope := map[string]struct{}{"nginx-ingress": {}}
	drift := call("k8s_list_pods", map[string]any{"namespace": "monitoring"})
	in := call("k8s_get_pod_logs", map[string]any{"namespace": "nginx-ingress", "pod_name": "x"})
	nsLess := call("alertmanager_get_alerts", nil)
	if got := OutOfScope([]wire.ContentBlock{drift, in, nsLess}, scope); !reflect.DeepEqual(got, []wire.ContentBlock{drift}) {
		t.Errorf("%v", got)
	}
}

func TestAnEmptyScopeDisablesTheLock(t *testing.T) {
	if got := OutOfScope([]wire.ContentBlock{call("k8s_list_pods", map[string]any{"namespace": "anything"})}, map[string]struct{}{}); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

// TS: an empty or non-string namespace never enters the scope, but an empty string IS a string
// outside it, so it is flagged once a scope exists.
func TestEmptyAndNonStringNamespaces(t *testing.T) {
	if got := NamespacesOf([]wire.ContentBlock{call("a", map[string]any{"namespace": ""}), call("b", map[string]any{"namespace": 5.0})}); len(got) != 0 {
		t.Errorf("%v", got)
	}
	scope := map[string]struct{}{"x": {}}
	empty, num := call("a", map[string]any{"namespace": ""}), call("b", map[string]any{"namespace": 5.0})
	if got := OutOfScope([]wire.ContentBlock{empty, num}, scope); !reflect.DeepEqual(got, []wire.ContentBlock{empty}) {
		t.Errorf("%v", got)
	}
}
