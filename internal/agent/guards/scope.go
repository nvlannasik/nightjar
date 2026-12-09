package guards

import wire "github.com/nvlannasik/nightjar/pkg/llm"

// nsOf is a tool call's `input.namespace` when it is a string.
func nsOf(t wire.ContentBlock) (string, bool) {
	s, ok := t.Input["namespace"].(string)
	return s, ok
}

// NamespacesOf is the conversation-mode scope lock's scope: the namespaces the FIRST tool round
// named. Namespace-less calls (prometheus/loki) add nothing; an empty result disables the lock.
func NamespacesOf(toolUses []wire.ContentBlock) map[string]struct{} {
	out := map[string]struct{}{}
	for _, t := range toolUses {
		if s, ok := nsOf(t); ok && s != "" {
			out[s] = struct{}{}
		}
	}
	return out
}

// OutOfScope are the calls that drift into a namespace outside scope. As in TS, an empty-string
// namespace is a string outside the scope.
func OutOfScope(toolUses []wire.ContentBlock, scope map[string]struct{}) []wire.ContentBlock {
	out := []wire.ContentBlock{}
	if len(scope) == 0 {
		return out
	}
	for _, t := range toolUses {
		if s, ok := nsOf(t); ok {
			if _, in := scope[s]; !in {
				out = append(out, t)
			}
		}
	}
	return out
}
