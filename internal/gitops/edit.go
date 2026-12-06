package gitops

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
)

// ChangeSpec is the edit a dry_run / open_pr asks for.
type ChangeSpec struct {
	Action    string // set_image | scale | set_resources
	Container string
	Component string // the workload's app.kubernetes.io/component, to pick a values sub-tree
	Changes   []sqsgitops.Change
}

// EditResult is a resolved edit or a refusal. TryBase on a refusal means the value is simply
// absent from the overlay, so the caller may retry with the base files. Drift is a finding, not
// a plain refusal: the repo declares the key but the cluster runs something else.
type EditResult struct {
	OK            bool
	Path          string
	ValuesKey     string
	Before, After string
	NewContent    string
	Original      string // the overlay file as read, when the edit is OK: what open_pr checks again
	Diff          string
	AddedFromBase bool
	Reason        string
	TryBase       bool
	Drift         *sqsgitops.Drift
}

func refuse(format string, a ...any) EditResult {
	return EditResult{Reason: fmt.Sprintf(format, a...)}
}

// str renders a JSON number or string the way JavaScript's String() does for the cases we see.
func str(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// Edit locates the overlay HelmRelease file among files and edits the value in it. When the
// value is not in the overlay and base is non-nil (nil = none supplied), its path is learned
// from base and added to the overlay.
func Edit(files []RepoFile, hr HelmRef, spec ChangeSpec, base []RepoFile) EditResult {
	hrFiles := ofName(files, hr.Name)
	switch len(hrFiles) {
	case 0:
		return refuse("no HelmRelease file for `%s/%s` found in the repo", hr.Namespace, hr.Name)
	case 1:
	default:
		return refuse("ambiguous: %d files define a HelmRelease named `%s` (%s)", len(hrFiles), hr.Name, joinPaths(hrFiles))
	}
	file := hrFiles[0]
	res := editInFile(file.Path, strings.Split(file.Content, "\n"), spec)
	if res.OK || !res.TryBase || base == nil {
		return res
	}
	return addFromBase(file, base, hr, spec)
}

func joinPaths(fs []RepoFile) string {
	p := make([]string, len(fs))
	for i, f := range fs {
		p[i] = f.Path
	}
	return strings.Join(p, ", ")
}

func component(spec ChangeSpec) string {
	if spec.Component == "" {
		return ""
	}
	return " even within component `" + spec.Component + "`"
}

func unifiedDiff(path string, lineIdx int, before, after string) string {
	return fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ line %d @@\n-%s\n+%s", path, path, lineIdx+1, before, after)
}

// editInFile is the in-overlay edit for image / scale / set_resources.
func editInFile(path string, lines []string, spec ChangeSpec) EditResult {
	leaves := scanLeaves(strings.Join(lines, "\n"))
	if spec.Action == "set_resources" {
		return resourceEdit(path, lines, leaves, spec)
	}
	specs, errText := searchSpecs(spec)
	if errText != "" {
		return refuse("%s", errText)
	}
	var ms []lineMatch
	for _, m := range findMatches(leaves, specs) {
		if _, ok := lineParts(lines[m.line], m.key, m.leaf); ok {
			ms = append(ms, m)
		}
	}
	ms = narrow(ms, func(m lineMatch) []string { return m.path }, spec.Component)
	switch {
	case len(ms) == 0:
		// drift beats "not set": the key IS declared here, just not with the running value
		if d := detectDrift(path, leaves, specs, spec.Component); d != nil {
			return EditResult{Reason: driftReason(d), Drift: d}
		}
		return EditResult{Reason: fmt.Sprintf("the value is not set in the overlay `%s`", path), TryBase: true}
	case len(ms) > 1:
		return refuse("ambiguous: %d lines in `%s` match the current value%s — refusing to guess", len(ms), path, component(spec))
	}
	m := ms[0]
	parts, _ := lineParts(lines[m.line], m.key, m.leaf)
	before := lines[m.line]
	after := parts.indent + m.key + ": " + m.quote + m.to + m.quote + parts.comment
	newLines := slices.Clone(lines)
	newLines[m.line] = after
	return EditResult{OK: true, Path: path, ValuesKey: m.key, Before: before, After: after, NewContent: strings.Join(newLines, "\n"), Diff: unifiedDiff(path, m.line, before, after)}
}

// detectDrift: the value search found nothing; exactly one key match with a different value is
// drift. Anything ambiguous stays nil (the caller falls back to the base-add path).
func detectDrift(path string, leaves []leaf, specs []searchSpec, comp string) *sqsgitops.Drift {
	for _, s := range specs {
		found := narrow(findKeyLines(leaves, s.keys), leafPath, comp)
		if len(found) != 1 || found[0].value == s.from {
			continue
		}
		return driftOf(path, strings.Join(found[0].path, "."), found[0].value, s.from)
	}
	return nil
}

func driftOf(path, key, git, cluster string) *sqsgitops.Drift {
	return &sqsgitops.Drift{Path: path, ValuesKey: key, GitValue: git, ClusterValue: cluster}
}

// driftReason is the one sentence the agent and the human both read; Git is the source of
// truth, so the fix is to reconcile the cluster back, not to write a PR.
func driftReason(d *sqsgitops.Drift) string {
	return fmt.Sprintf("cluster/GitOps drift: `%s` is `%s` in `%s` but the cluster is running `%s` — "+
		"something changed the cluster outside the GitOps repo. The repo is the source of truth, so the fix is a Flux reconcile "+
		"(restoring `%s`), not a PR. Open a PR only if `%s` is the value that should be declared.",
		d.ValuesKey, d.GitValue, d.Path, d.ClusterValue, d.GitValue, d.ClusterValue)
}

type lineText struct{ indent, comment string }

// lineParts reads the indent and trailing comment (with its leading space) off the line of l,
// requiring the line to hold exactly `key: <value>[ # comment]`. False for anything else (flow
// style, a multi-line scalar), which the edit must not touch.
func lineParts(line, key string, l leaf) (lineText, bool) {
	trimmed := strings.TrimLeft(line, " \t")
	indent := line[:len(line)-len(trimmed)]
	rest, ok := strings.CutPrefix(trimmed, key+":")
	if !ok {
		return lineText{}, false
	}
	rest = strings.TrimLeft(rest, " \t")
	body := l.value
	if l.quote != "" {
		body = l.quote + l.value + l.quote
	}
	tail, ok := strings.CutPrefix(rest, body)
	if !ok {
		return lineText{}, false
	}
	if strings.TrimSpace(tail) == "" {
		return lineText{indent: indent}, true
	}
	if c := strings.TrimLeft(tail, " \t"); strings.HasPrefix(c, "#") {
		return lineText{indent: indent, comment: " " + c}, true
	}
	return lineText{}, false
}
