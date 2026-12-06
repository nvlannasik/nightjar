package gitops

import (
	"fmt"
	"slices"
	"strings"
)

// resourceMatches finds the leaf `<leafKey>` whose enclosing block is `<parentKey>` and that sits
// under a `resources` block (this is how limits.memory is told from requests.memory). from ""
// matches whatever value the key holds (drift detection).
func resourceMatches(leaves []leaf, parentKey, leafKey, from string) []leaf {
	var out []leaf
	for _, l := range leaves {
		if l.key != leafKey || (from != "" && l.value != from) || len(l.path) < 2 || l.path[len(l.path)-2] != parentKey {
			continue
		}
		if slices.Contains(l.path[:len(l.path)-1], "resources") {
			out = append(out, l)
		}
	}
	return out
}

type appliedEdit struct {
	line          int
	before, after string
}

// resourceEdit: each change (`limits.memory`, `requests.cpu`, ...) is one nested leaf edit. All
// must resolve uniquely, on distinct lines.
func resourceEdit(path string, lines []string, leaves []leaf, spec ChangeSpec) EditResult {
	newLines := slices.Clone(lines)
	var applied []appliedEdit
	for _, c := range spec.Changes {
		parent, leafKey, ok := splitResourceField(c.Field)
		if !ok {
			return refuse("unexpected resource field `%s` (expected <requests|limits>.<cpu|memory>)", c.Field)
		}
		from := str(c.From)
		ms := narrow(resourceMatches(leaves, parent, leafKey, from), leafPath, spec.Component)
		if len(ms) == 0 {
			return resourceAbsent(path, leaves, parent, leafKey, c.Field, from, spec.Component)
		}
		if len(ms) > 1 {
			return refuse("ambiguous: %d lines match `resources.%s` in `%s`%s — refusing to guess", len(ms), c.Field, path, component(spec))
		}
		m := ms[0]
		parts, ok := lineParts(lines[m.line], leafKey, m)
		if !ok {
			return EditResult{Reason: fmt.Sprintf("`resources.%s` is not set in the overlay `%s`", c.Field, path), TryBase: true}
		}
		if slices.ContainsFunc(applied, func(a appliedEdit) bool { return a.line == m.line }) {
			return refuse("two changes resolved to the same line in `%s`", path)
		}
		after := parts.indent + leafKey + ": " + m.quote + str(c.To) + m.quote + parts.comment
		newLines[m.line] = after
		applied = append(applied, appliedEdit{m.line, lines[m.line], after})
	}
	if len(applied) == 0 {
		return refuse("no resource changes provided")
	}
	return resourceResult(path, spec, applied, newLines)
}

func splitResourceField(field string) (parent, leafKey string, ok bool) {
	p := strings.Split(field, ".")
	if len(p) != 2 || p[0] == "" || p[1] == "" {
		return "", "", false
	}
	return p[0], p[1], true
}

// resourceAbsent: same drift-vs-absent distinction as editInFile, re-scanning by key alone.
func resourceAbsent(path string, leaves []leaf, parent, leafKey, field, from, comp string) EditResult {
	byKey := narrow(resourceMatches(leaves, parent, leafKey, ""), leafPath, comp)
	if len(byKey) == 1 && byKey[0].value != from {
		d := driftOf(path, "resources."+field, byKey[0].value, from)
		return EditResult{Reason: driftReason(d), Drift: d}
	}
	return EditResult{Reason: fmt.Sprintf("`resources.%s` is not set in the overlay `%s`", field, path), TryBase: true}
}

func resourceResult(path string, spec ChangeSpec, applied []appliedEdit, newLines []string) EditResult {
	sorted := slices.Clone(applied)
	slices.SortFunc(sorted, func(a, b appliedEdit) int { return a.line - b.line })
	diff := []string{"--- a/" + path, "+++ b/" + path}
	for _, e := range sorted {
		diff = append(diff, fmt.Sprintf("@@ line %d @@\n-%s\n+%s", e.line+1, e.before, e.after))
	}
	keys := make([]string, len(spec.Changes))
	for i, c := range spec.Changes {
		keys[i] = c.Field
	}
	return EditResult{
		OK: true, Path: path, ValuesKey: strings.Join(keys, ", "),
		Before: strings.TrimSpace(applied[0].before), After: strings.TrimSpace(applied[0].after),
		NewContent: strings.Join(newLines, "\n"), Diff: strings.Join(diff, "\n"),
	}
}
