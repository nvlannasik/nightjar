package guards

import wire "github.com/nvlannasik/nightjar/pkg/llm"

// nsOf is a tool call's `input.namespace` when it is a string.
func nsOf(t wire.ContentBlock) (string, bool) {
	s, ok := t.Input["namespace"].(string)
	return s, ok
}

// NamespacesOf is the conversation-mode scope lock's scope: the namespaces the FIRST tool round
// named, de-duplicated in first-seen order (TS returns a Set, and the refusal text and the
// scope-lock gate detail list it in that order). Namespace-less calls add nothing; an empty
// result disables the lock.
func NamespacesOf(toolUses []wire.ContentBlock) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, t := range toolUses {
		if s, ok := nsOf(t); ok && s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// OutOfScope are the calls that drift into a namespace outside scope. As in TS, an empty-string
// namespace is a string outside the scope.
func OutOfScope(toolUses []wire.ContentBlock, scope []string) []wire.ContentBlock {
	out := []wire.ContentBlock{}
	if len(scope) == 0 {
		return out
	}
	in := make(map[string]bool, len(scope))
	for _, s := range scope {
		in[s] = true
	}
	for _, t := range toolUses {
		if s, ok := nsOf(t); ok && !in[s] {
			out = append(out, t)
		}
	}
	return out
}
