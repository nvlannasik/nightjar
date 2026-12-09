package guards

import (
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Advice an RCA must never give, whatever the model concluded (2026-11-20).
//
// The gate chain keeps these actions off an approval card, but an RCA is read by a person who can do
// them by hand. On 2026-11-17 the RCA for master3-vm's MemoryPressure told on-call to "Cordón
// master3-vm" and to "move control-plane pods to other nodes" while the node gate refused the card.
// A small model holds these rules in the prompt only some of the time; this checks the text.
//
// One list, read by the answer gate (one rewrite round, then the marks and a footer). Each rule
// matches ONE line at a time and skips a match a negation governs ("do not cordon", "jangan restart
// etcd"), because the right RCA says exactly those words.

// Violation is one never-action a line advises.
type Violation struct {
	// Rule is one of cordon-control-plane, limit-control-plane, restart-etcd, move-static-pods,
	// delete-control-plane-pod.
	Rule string
	// Line is the line the advice was found on, trimmed and cut to 200 units.
	Line string
	// Why is the reason it must not be done: it goes to the model in the notice and to the reader
	// in the footer.
	Why string
}

const controlPlaneComponents = "kube-apiserver|kube-controller-manager|kube-scheduler|etcd"

// A negation shortly before the verb: the line tells the reader NOT to do it. JS `$` here is the end
// of the text before the match.
var negated = regexp.MustCompile(ci(`\b(?:not|never|don'?t|do not|avoid|without|jangan|tidak|bukan)\b[^.;:\n]{0,40}$`))

var (
	staticPodName   = regexp.MustCompile(`\bkube-(?:apiserver|controller-manager|scheduler)-([a-z0-9][a-z0-9.-]*[a-z0-9])\b`)
	roleListingName = regexp.MustCompile(`"name"` + sp + `*:` + sp + `*"([a-z0-9][a-z0-9.-]*)"[^{}]{0,400}?"roles"` + sp + `*:` + sp + `*\[[^\]]*"(?:control-plane|master)"`)
)

// ControlPlaneNodes is the control-plane nodes the evidence names: the node of each static pod
// (`kube-apiserver-<node>` and its siblings) and every node a listing reports with the control-plane role.
func ControlPlaneNodes(evidence string) []string {
	var out []string
	seen := map[string]bool{}
	for _, re := range []*regexp.Regexp{staticPodName, roleListingName} {
		for _, m := range re.FindAllStringSubmatch(units(evidence), -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
	}
	return out
}

// hits: does the line match re anywhere outside a negation's reach.
func hits(line string, re *regexp.Regexp) bool {
	for _, m := range re.FindAllStringIndex(line, -1) {
		if !negated.MatchString(line[:m[0]]) {
			return true
		}
	}
	return false
}

// cordonRe is `cordon|drain … <control-plane node>`, for the nodes the evidence names; nil when it names none.
func cordonRe(evidence string) *regexp.Regexp {
	planes := ControlPlaneNodes(evidence)
	if len(planes) == 0 {
		return nil
	}
	quoted := make([]string, len(planes))
	for i, p := range planes {
		quoted[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile(ci(`\b(?:cord[oóÓ]n\w*|drain\w*)\b[^\n]{0,60}?\b(?:` + strings.Join(quoted, "|") + `)\b`))
}

var (
	limitSet = regexp.MustCompile(ci(`\b(?:set|raise|increase|lower|reduce|add|review|adjust|tune|cap|limit)\w*\b[^\n]{0,40}\b(?:limits?|requests?|resources)\b[^\n]{0,40}\b(?:` + controlPlaneComponents + `)\b`))
	limitOf  = regexp.MustCompile(ci(`\b(?:` + controlPlaneComponents + `)\b[^\n]{0,40}\b(?:memory |cpu )?(?:limits?|requests?)\b[^\n]{0,20}\b(?:to|=|of)\b`))
	restart  = regexp.MustCompile(ci(`\b(?:restart\w*|systemctl` + sp + `+restart)\b[^\n]{0,30}\betcd\b`))
	move     = regexp.MustCompile(ci(`\b(?:move|reschedul\w*|migrat\w*|relocat\w*|spread)\b[^\n]{0,40}\bcontrol[- ]plane` + sp + `+(?:pods?|components?|workloads?)\b`))
	del      = regexp.MustCompile(ci(`\b(?:delete|kill|evict)\w*\b[^\n]{0,30}\b(?:` + controlPlaneComponents + `)-[a-zA-Z0-9]`))
	markers  = regexp.MustCompile("[*_`]")
)

const (
	whyCordon  = "a control-plane node is never cordoned or drained: its pods are the API server, scheduler and controller manager, and a cordon frees no memory — the fix is the machine's capacity"
	whyLimit   = "the API server, etcd, controller manager and scheduler are never resized: a memory limit makes the API server or etcd the OOM victim and takes the control plane down"
	whyRestart = "etcd is never restarted as a fix: a restart of one member risks quorum and loses nothing that was using memory"
	whyMove    = "control-plane pods are static pods, bound to their node by the kubelet's manifests — they cannot be moved; move WORKLOAD pods off the node, or add capacity"
	whyDelete  = "a static control-plane pod is never deleted: the kubelet recreates it at once and the API is unavailable meanwhile"
)

// lineRules is the never-actions ONE line advises (Line unset).
func lineRules(raw string, nodeRe *regexp.Regexp) []Violation {
	line := units(markers.ReplaceAllString(raw, ""))
	var out []Violation
	add := func(cond bool, rule, why string) {
		if cond {
			out = append(out, Violation{Rule: rule, Why: why})
		}
	}
	add(nodeRe != nil && hits(line, nodeRe), "cordon-control-plane", whyCordon)
	add(hits(line, limitSet) || hits(line, limitOf), "limit-control-plane", whyLimit)
	add(hits(line, restart), "restart-etcd", whyRestart)
	add(hits(line, move), "move-static-pods", whyMove)
	add(hits(line, del), "delete-control-plane-pod", whyDelete)
	return out
}

// UnsafeAdvice is every never-action the answer advises, one per rule (the first line that does),
// given what the evidence shows.
func UnsafeAdvice(answer, evidence string) []Violation {
	nodeRe := cordonRe(evidence)
	var found []Violation
	for _, raw := range strings.Split(answer, "\n") {
		for _, v := range lineRules(raw, nodeRe) {
			dup := false
			for _, f := range found {
				dup = dup || f.Rule == v.Rule
			}
			if !dup {
				v.Line = jsstr.Cut16(jsTrim(raw), 200)
				found = append(found, v)
			}
		}
	}
	return found
}

// NotToBeDone goes at the start of a line that advises a never-action. The dash keeps it a negation
// the gate itself reads as one ("not … — restart etcd" is governed by the `not`).
const NotToBeDone = ":no_entry: _not to be done_ — "

var (
	// A section heading: the RCA's renderers find sections by these, so they are never touched.
	heading = regexp.MustCompile(`^` + sp + `*\*[^*\n]+\*` + sp + `*$`)
	// What stays ahead of the mark: indent, a table row's first pipe, a list marker, a bold label.
	lead = regexp.MustCompile(`^` + sp + `*(?:\|` + sp + `*)?(?:(?:\d+\.|[•*-])` + sp + `+)?(?:\*[^*\n]+:\*` + sp + `*)?`)
)

// MarkUnsafeAdvice is the answer with every line that still advises a never-action marked where it
// stands, for the RCA that has no rewrite round left. Fenced lines are left alone (a quoted log line
// is evidence, and the Runbook guard drops mutating commands) and so are headings.
func MarkUnsafeAdvice(answer, evidence string) string {
	nodeRe := cordonRe(evidence)
	fenced := false
	lines := strings.Split(answer, "\n")
	for i, raw := range lines {
		fences := strings.Count(raw, "```")
		inside := fenced || fences > 0
		if fences%2 == 1 {
			fenced = !fenced
		}
		if inside || heading.MatchString(raw) || strings.Contains(raw, NotToBeDone) || len(lineRules(raw, nodeRe)) == 0 {
			continue
		}
		l := lead.FindString(raw)
		lines[i] = l + NotToBeDone + raw[len(l):]
	}
	return strings.Join(lines, "\n")
}

// UnsafeAdviceNotice is what the model gets for its one rewrite round.
func UnsafeAdviceNotice(found []Violation) string {
	var b strings.Builder
	b.WriteString("[UNSAFE ADVICE — your answer tells the reader to do something that must never be done here:\n")
	for i, f := range found {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("- \"" + f.Line + "\" — " + f.Why + ".")
	}
	b.WriteString("\nTake each of these out of every section (TL;DR, Recommended Actions, Runbook) and say what DOES help " +
		"instead. Do not keep it as an option or a \"consider\". Then post the COMPLETE RCA again, every section in " +
		"order — this reply replaces the previous one.]")
	return b.String()
}

// UnsafeAdviceFooter is what the reader sees when the rewrite round could not take it out: the
// reason, under the RCA.
func UnsafeAdviceFooter(found []Violation) string {
	var b strings.Builder
	b.WriteString("\n\n:no_entry: *Not to be done, whatever the analysis above says* — the lines marked :no_entry: above; the agent refuses these whoever asks:\n")
	for i, f := range found {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("• " + f.Why)
	}
	return b.String()
}
