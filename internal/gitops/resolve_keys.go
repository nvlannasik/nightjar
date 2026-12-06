package gitops

import (
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// HelmRef names a HelmRelease.
type HelmRef = sqsgitops.HelmRef

// leaf is a `key: scalar` pair on one line inside a block mapping; path holds the ancestor
// keys then the key itself.
type leaf struct {
	key, value string
	path       []string
	line       int // 0-based
	quote      string
}

// scanLeaves lists every leaf of every document, in file order. Sequences and flow collections
// are not entered (the line-level edit cannot address them); block scalars are not leaves.
func scanLeaves(content string) []leaf {
	var out []leaf
	for _, root := range decodeDocs(content) {
		walkMapping(root, nil, &out)
	}
	return out
}

func walkMapping(n *yaml.Node, anc []string, out *[]leaf) {
	if n.Kind != yaml.MappingNode || n.Style&yaml.FlowStyle != 0 {
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode {
			continue
		}
		path := append(append([]string{}, anc...), k.Value)
		switch {
		case v.Kind == yaml.MappingNode:
			walkMapping(v, path, out)
		case v.Kind == yaml.ScalarNode && v.Value != "" && v.Line == k.Line && v.Style&(yaml.LiteralStyle|yaml.FoldedStyle) == 0:
			*out = append(*out, leaf{key: k.Value, value: v.Value, path: path, line: k.Line - 1, quote: quoteOf(v)})
		}
	}
}

func quoteOf(v *yaml.Node) string {
	switch {
	case v.Style&yaml.DoubleQuotedStyle != 0:
		return `"`
	case v.Style&yaml.SingleQuotedStyle != 0:
		return "'"
	}
	return ""
}

// narrow keeps only the matches under the target component's sub-tree (its key appears in the
// path). No component, or a filter that does not narrow to exactly one, returns the originals:
// the caller then refuses on ambiguity, never guesses.
func narrow[T any](matches []T, pathOf func(T) []string, component string) []T {
	if len(matches) <= 1 || component == "" {
		return matches
	}
	var kept []T
	for _, m := range matches {
		for _, p := range pathOf(m) {
			if p == component {
				kept = append(kept, m)
				break
			}
		}
	}
	if len(kept) == 1 {
		return kept
	}
	return matches
}

func leafPath(l leaf) []string { return l.path }

// searchSpec is one (candidate keys, from -> to) search for an action.
type searchSpec struct {
	keys     []string
	from, to string
}

// searchSpecs builds the line-based searches for set_image and scale. set_resources is nested
// and multi-line, handled by resourceEdit.
func searchSpecs(spec ChangeSpec) ([]searchSpec, string) {
	switch spec.Action {
	case "set_image":
		if len(spec.Changes) == 0 {
			return nil, "no image change provided"
		}
		c := spec.Changes[0]
		from, to := str(c.From), str(c.To)
		specs := []searchSpec{{keys: []string{"image"}, from: from, to: to}}
		ft, ok1 := TagOf(from)
		tt, ok2 := TagOf(to)
		if ok1 && ok2 {
			specs = append(specs, searchSpec{keys: []string{"tag"}, from: ft, to: tt})
		}
		return specs, ""
	case "scale":
		if len(spec.Changes) == 0 {
			return nil, "no replica change provided"
		}
		c := spec.Changes[0]
		return []searchSpec{{keys: []string{"replicaCount", "replicas"}, from: str(c.From), to: str(c.To)}}, ""
	}
	return nil, "internal: set_resources must not reach searchSpecs"
}

type lineMatch struct {
	leaf
	to string
}

// findMatches: every leaf whose key is in a spec's keys and whose value is that spec's from.
func findMatches(leaves []leaf, specs []searchSpec) []lineMatch {
	var out []lineMatch
	for _, l := range leaves {
		for _, s := range specs {
			for _, k := range s.keys {
				if l.key == k && l.value == s.from {
					out = append(out, lineMatch{leaf: l, to: s.to})
				}
			}
		}
	}
	return out
}

// findKeyLines is findMatches keyed on the key only: whatever value is there is captured. It is
// what tells "the overlay is silent on this key" from "the overlay sets it to something else".
func findKeyLines(leaves []leaf, keys []string) []leaf {
	var out []leaf
	for _, l := range leaves {
		for _, k := range keys {
			if l.key == k {
				out = append(out, l)
			}
		}
	}
	return out
}

// FindKey finds where valuesKey (a leaf key name) holds running in doc: the line of the key
// holding the running value, or of the single declaration with another value (Drift). False
// when absent or ambiguous.
func FindKey(doc, valuesKey, running string) (sqsgitops.GitKey, bool) {
	hit, _ := locateLeaves(scanLeaves(doc), "", []searchSpec{{keys: []string{valuesKey}, from: running}}, "")
	return hit, hit.Line > 0
}

// locateLeaves is the read-only search shared by FindKey and Locate: the match for the running
// value, else the lone declaration of the key (drift). ambiguous is true when several lines
// could hold it.
func locateLeaves(leaves []leaf, path string, specs []searchSpec, component string) (key sqsgitops.GitKey, ambiguous bool) {
	matches := narrow(findMatches(leaves, specs), func(m lineMatch) []string { return m.path }, component)
	if len(matches) > 1 {
		return key, true
	}
	if len(matches) == 1 {
		m := matches[0]
		return sqsgitops.GitKey{Path: path, Line: m.line + 1, Key: strings.Join(m.path, "."), GitValue: m.value}, false
	}
	for _, s := range specs {
		found := narrow(findKeyLines(leaves, s.keys), leafPath, component)
		if len(found) != 1 {
			continue
		}
		g := found[0]
		return sqsgitops.GitKey{Path: path, Line: g.line + 1, Key: strings.Join(g.path, "."), GitValue: g.value, Drift: g.value != s.from}, false
	}
	return key, false
}
