package gitops

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// baseMatcher says which base leaf's path to replicate in the overlay.
type baseMatcher struct {
	leafKeys            []string
	parentKey, ancestor string
	from, label         string
	to                  string // the YAML scalar to write
	display             string
}

// baseMatchers: only scale and set_resources support base-add (image tags live in overlays).
func baseMatchers(spec ChangeSpec) ([]baseMatcher, string) {
	switch spec.Action {
	case "scale":
		if len(spec.Changes) == 0 {
			return nil, "no replica change provided"
		}
		c := spec.Changes[0]
		n, err := strconv.ParseFloat(str(c.To), 64)
		if err != nil {
			return nil, "the replica count is not a number"
		}
		to := strconv.FormatFloat(n, 'f', -1, 64)
		return []baseMatcher{{leafKeys: []string{"replicaCount", "replicas"}, ancestor: "values", from: str(c.From), label: "replicaCount", to: to, display: to}}, ""
	case "set_resources":
		var out []baseMatcher
		for _, c := range spec.Changes {
			parent, leafKey, ok := splitResourceField(c.Field)
			if !ok {
				return nil, fmt.Sprintf("unexpected resource field `%s` (expected <requests|limits>.<cpu|memory>)", c.Field)
			}
			out = append(out, baseMatcher{leafKeys: []string{leafKey}, parentKey: parent, ancestor: "resources", from: str(c.From), label: "resources." + c.Field, to: yamlScalar(str(c.To)), display: str(c.To)})
		}
		return out, ""
	}
	return nil, "not supported by base-add"
}

// yamlScalar renders s as a plain scalar, quoted only when plain would read back as a non-string.
func yamlScalar(s string) string {
	var back any
	if out, err := yaml.Marshal(s); err == nil && yaml.Unmarshal(out, &back) == nil && back == s {
		return strings.TrimRight(string(out), "\n")
	}
	return strconv.Quote(s)
}

// keyPaths: full paths (from the document root) of the leaves a matcher selects, by key only.
func keyPaths(leaves []leaf, m baseMatcher) []leafPathBox {
	var out []leafPathBox
	for _, l := range leaves {
		if !slices.Contains(m.leafKeys, l.key) {
			continue
		}
		if m.parentKey != "" && (len(l.path) < 2 || l.path[len(l.path)-2] != m.parentKey) {
			continue
		}
		if m.ancestor != "" && !slices.Contains(l.path[:len(l.path)-1], m.ancestor) {
			continue
		}
		out = append(out, leafPathBox{l.path})
	}
	return out
}

type leafPathBox struct{ path []string }

func addFromBase(overlay RepoFile, base []RepoFile, hr HelmRef, spec ChangeSpec) EditResult {
	matchers, errText := baseMatchers(spec)
	if errText != "" {
		return refuse("the value is not set in the overlay and can't be auto-added for this action — set it in the overlay values first")
	}
	baseHr := ofName(base, hr.Name)
	if len(baseHr) == 0 {
		return refuse("the value is set in neither the overlay nor base — it relies on a chart default; set it explicitly in the overlay values first")
	}
	if len(baseHr) > 1 {
		return refuse("ambiguous: %d base files define a HelmRelease named `%s`", len(baseHr), hr.Name)
	}
	baseLeaves := scanLeaves(baseHr[0].Content)
	content := overlay.Content
	var added, keys []string
	for _, m := range matchers {
		paths := narrow(keyPaths(baseLeaves, m), func(b leafPathBox) []string { return b.path }, spec.Component)
		if len(paths) == 0 {
			return refuse("`%s` isn't set in base either — it's a chart default; set it explicitly in the overlay", m.label)
		}
		if len(paths) > 1 {
			return refuse("ambiguous: `%s` appears %d× in base%s — refusing to guess where to override", m.label, len(paths), component(spec))
		}
		path := paths[0].path
		next, existing, found, why := insertPath(content, hr.Name, path, m.to)
		switch {
		case why != "":
			return refuse("`%s` can't be added to the overlay `%s`: %s", m.label, overlay.Path, why)
		case found:
			// The overlay sets the key to another value (a stale `from`): adding would replace
			// a deliberate value while the diff read as a clean insertion. Refuse instead.
			return refuse("`%s` IS already set to `%s` in the overlay `%s`, but the incident context expected `%s` — the context is stale, so overriding it now could undo a deliberate change. Re-check the current value and re-run.", m.label, existing, overlay.Path, m.from)
		}
		content = next
		rel := strings.Join(path[min(2, len(path)):], ".") // strip spec.values for display
		added, keys = append(added, rel+" = "+m.display), append(keys, rel)
	}
	return EditResult{
		OK: true, Path: overlay.Path, ValuesKey: strings.Join(keys, ", "),
		Before: "(not in overlay — added from base)", After: strings.Join(added, ", "),
		NewContent: content, Diff: additiveDiff(overlay.Path, overlay.Content, content), AddedFromBase: true,
	}
}

// additiveDiff: anything from prev that did not survive is reported as a removal rather than
// dropped — a human approves this diff, so it must never claim a change is purely additive when
// it is not.
func additiveDiff(path, prev, next string) string {
	a, b := strings.Split(prev, "\n"), strings.Split(next, "\n")
	var added []string
	i := 0
	for _, line := range b {
		if i < len(a) && a[i] == line {
			i++
		} else {
			added = append(added, "+"+line)
		}
	}
	out := []string{"--- a/" + path, "+++ b/" + path, "@@ added to spec.values @@"}
	out = append(out, added...)
	for _, line := range a[i:] {
		out = append(out, "-"+line)
	}
	return strings.Join(out, "\n")
}

// helmReleaseDoc picks the one document that is the named HelmRelease.
func helmReleaseDoc(docs []*yaml.Node, name string) (*yaml.Node, string) {
	var hit []*yaml.Node
	for _, d := range docs {
		if scalarAt(d, "kind") == "HelmRelease" && scalarAt(mapAt(d, "metadata"), "name") == name {
			hit = append(hit, d)
		}
	}
	switch len(hit) {
	case 0:
		return nil, "no document in the file is the HelmRelease `" + name + "`"
	case 1:
		return hit[0], ""
	}
	return nil, fmt.Sprintf("%d documents in the file are the HelmRelease `%s`", len(hit), name)
}

func valueAt(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func mapAt(n *yaml.Node, key string) *yaml.Node { return valueAt(n, key) }

func scalarAt(n *yaml.Node, key string) string {
	if v := valueAt(n, key); v != nil && v.Kind == yaml.ScalarNode {
		return v.Value
	}
	return ""
}

// indentStep is the file's own nesting step: the first block mapping nested in a block mapping.
func indentStep(n *yaml.Node) int {
	if n.Kind != yaml.MappingNode || n.Style&yaml.FlowStyle != 0 {
		return 0
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		v := n.Content[i+1]
		if v.Kind == yaml.MappingNode && v.Style&yaml.FlowStyle == 0 && len(v.Content) > 0 {
			if d := v.Content[0].Column - n.Content[i].Column; d > 0 {
				return d
			}
		}
	}
	for i := 1; i < len(n.Content); i += 2 {
		if d := indentStep(n.Content[i]); d > 0 {
			return d
		}
	}
	return 0
}

// insertPath adds path = value to the named HelmRelease document as new lines under the deepest
// block mapping that already exists on it — a text insertion, so nothing else in the file is
// re-emitted. found reports the key already being there (existing is its value). why is a refusal.
func insertPath(content, name string, path []string, value string) (out, existing string, found bool, why string) {
	root, why := helmReleaseDoc(decodeDocs(content), name)
	if root == nil {
		return "", "", false, why
	}
	n, key, depth := root, (*yaml.Node)(nil), 0
	for depth < len(path) && n.Kind == yaml.MappingNode && n.Style&yaml.FlowStyle == 0 {
		i := slices.IndexFunc(n.Content, func(c *yaml.Node) bool { return c.Kind == yaml.ScalarNode && c.Value == path[depth] })
		if i < 0 || i%2 == 1 {
			break
		}
		key = n.Content[i]
		if depth == len(path)-1 {
			return "", n.Content[i+1].Value, true, ""
		}
		n, depth = n.Content[i+1], depth+1
	}
	step := max(indentStep(root), 2)
	lines := strings.Split(content, "\n")
	var at, indent int
	switch {
	case n.Kind == yaml.MappingNode && n.Style&yaml.FlowStyle == 0 && len(n.Content) > 0:
		indent = n.Content[0].Column - 1
		at = blockEnd(lines, n.Content[0].Line, indent)
	case key != nil && n.Kind == yaml.ScalarNode && n.Value == "" && n.Tag == "!!null":
		at, indent = key.Line, key.Column-1+step
	default:
		return "", "", false, "the block it belongs to is not a block mapping"
	}
	return insertLines(content, lines, at, indent, step, path[depth:], len(path)-depth-1, value), "", false, ""
}

// insertLines puts the new nested keys (the last one carrying value) after line at, following
// the file's line ending. After an unterminated last line, that line is terminated and the last
// new line is left unterminated, so the file ends as it did.
func insertLines(content string, lines []string, at, indent, step int, keys []string, last int, value string) string {
	cr := ""
	if strings.Contains(content, "\r\n") {
		cr = "\r"
	}
	eof := at == len(lines)
	if eof && cr != "" && !strings.HasSuffix(lines[at-1], "\r") {
		lines[at-1] += cr
	}
	add := make([]string, 0, len(keys))
	for i, k := range keys {
		line := strings.Repeat(" ", indent+step*i) + k + ":"
		if i == last {
			line += " " + value
			if eof {
				cr = ""
			}
		}
		add = append(add, line+cr)
	}
	return strings.Join(slices.Insert(lines, at, add...), "\n")
}

// blockEnd is the 1-based last line of the block whose first line is first and whose keys sit at
// indent: the last content line before one indented less (or a document marker). Any line
// indented deeper than the keys is content whatever it starts with (a `#` line can belong to a
// block scalar); only blank lines and comments at or below the keys' indent are skipped. A
// multi-line scalar or flow collection, indented deeper than its key, stays inside.
func blockEnd(lines []string, first, indent int) int {
	end := first
	for i := first; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			continue
		}
		deep := len(lines[i]) - len(strings.TrimLeft(lines[i], " \t"))
		if isDocMarker(t, lines[i]) || deep < indent {
			break
		}
		if strings.HasPrefix(t, "#") && deep <= indent {
			continue
		}
		end = i + 1
	}
	return end
}

// isDocMarker: `---` or `...` at column 0, followed by whitespace or the end of the line.
func isDocMarker(trimmed, line string) bool {
	if !strings.HasPrefix(line, "---") && !strings.HasPrefix(line, "...") {
		return false
	}
	return len(trimmed) == 3 || trimmed[3] == ' ' || trimmed[3] == '\t'
}
