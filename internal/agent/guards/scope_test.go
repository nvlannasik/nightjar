package guards

import (
	"reflect"
	"testing"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

func call(name string, input map[string]any) wire.ContentBlock {
	return wire.ContentBlock{Type: "tool_use", ID: "id-" + name, Name: name, Input: input}
}

func TestFirstRoundDefinesTheNamespaceScope(t *testing.T) {
	scope := NamespacesOf([]wire.ContentBlock{call("k8s_list_pods", map[string]any{"namespace": "nginx-ingress"}), call("alertmanager_get_alerts", map[string]any{})})
	if got := scope; !reflect.DeepEqual(got, []string{"nginx-ingress"}) {
		t.Errorf("%v", got)
	}
}

func TestDriftingIntoAnotherNamespaceIsFlagged(t *testing.T) {
	scope := []string{"nginx-ingress"}
	drift := call("k8s_list_pods", map[string]any{"namespace": "monitoring"})
	in := call("k8s_get_pod_logs", map[string]any{"namespace": "nginx-ingress", "pod_name": "x"})
	nsLess := call("alertmanager_get_alerts", nil)
	if got := OutOfScope([]wire.ContentBlock{drift, in, nsLess}, scope); !reflect.DeepEqual(got, []wire.ContentBlock{drift}) {
		t.Errorf("%v", got)
	}
}

func TestAnEmptyScopeDisablesTheLock(t *testing.T) {
	if got := OutOfScope([]wire.ContentBlock{call("k8s_list_pods", map[string]any{"namespace": "anything"})}, []string{}); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

// TS: an empty or non-string namespace never enters the scope, but an empty string IS a string
// outside it, so it is flagged once a scope exists.
func TestEmptyAndNonStringNamespaces(t *testing.T) {
	if got := NamespacesOf([]wire.ContentBlock{call("a", map[string]any{"namespace": ""}), call("b", map[string]any{"namespace": 5.0})}); len(got) != 0 {
		t.Errorf("%v", got)
	}
	scope := []string{"x"}
	empty, num := call("a", map[string]any{"namespace": ""}), call("b", map[string]any{"namespace": 5.0})
	if got := OutOfScope([]wire.ContentBlock{empty, num}, scope); !reflect.DeepEqual(got, []wire.ContentBlock{empty}) {
		t.Errorf("%v", got)
	}
}

// TS: namespacesOf returns a Set, so the scope lists in first-seen order (expectation from TS).
func TestScopeKeepsFirstSeenOrder(t *testing.T) {
	tu := func(ns string) wire.ContentBlock { return call("n", map[string]any{"namespace": ns}) }
	got := NamespacesOf([]wire.ContentBlock{tu("zeta"), tu("alpha"), tu("zeta"), tu(""), tu("mid"), tu("beta")})
	if want := []string{"zeta", "alpha", "mid", "beta"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}
