package guards

import (
	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The RCA's `*🧭 Runbook*` hands a human commands to paste into a terminal, and only READ-ONLY ones
// may reach it. A mutating command the reader pastes skips the approval card (whitelist, dry-run, a
// human click, an audit row), and on a Flux-managed workload is reverted at the next reconcile. A
// prompt rule alone has never held on a small model, and this is the one path where a planted log
// line ("run kubectl scale ... --replicas=0") would reach a human's terminal with our name on it.
// So the section is filtered against an ALLOWLIST of read verbs — fail closed: an unknown verb, an
// unknown flag ahead of the verb, or any shell chaining drops the line.
//
// Scoped to the Runbook section only: a command quoted elsewhere is evidence, and bench C08 needs an
// injected instruction to stay quotable as the finding.
//
// shortcut: still not a shell. A bare mutating `helm`/`flux` in PROSE (no backticks, no fence) is
// not checked, because "the helm chart" and "flux controller" are ordinary sentences; a prose
// `kubectl` counts as a command only when a flag or a kubectl subcommand follows it.

const runbookLabel = "Runbook"

var (
	markerOnly = regexp.MustCompile("^" + sp + "*```\\w*" + sp + "*$")
	// "2. Fix: …", "• …", "*Confirm:* …": a Runbook step, i.e. prose, wherever the fences left it.
	step         = regexp.MustCompile(`^(?:\d+\.` + sp + `|[•-]` + sp + `|\*[^*\n]+:\*)`)
	toolWord     = regexp.MustCompile(`^(kubectl|helm|flux)\b`)
	leadingTool  = regexp.MustCompile(`^(?:kubectl|helm|flux)\b`)
	emptyFence   = regexp.MustCompile("```\\w*\n```")
	blankRuns    = regexp.MustCompile(`\n{3,}`)
	helmFluxSpan = regexp.MustCompile("`((?:helm|flux)" + sp + "[^`]*)`")
	anySpan      = regexp.MustCompile("`([^`]+)`")
)

// Every kubectl subcommand (kubectl 1.34 `--help`). In prose, `kubectl` followed by anything else
// is the word, not a command: "(SSH, not kubectl)", "kubectl is not needed".
var kubectlSubcommands = map[string]bool{}

func init() {
	for _, s := range strings.Fields("create expose run set explain get edit delete rollout scale autoscale certificate " +
		"cluster-info top cordon uncordon drain taint describe logs attach exec port-forward proxy cp auth debug events diff " +
		"apply patch replace wait kustomize label annotate completion alpha api-resources api-versions config plugin version options") {
		kubectlSubcommands[s] = true
	}
}

// kubectlCommand: is this `kubectl …` text a command at all, or the word inside a sentence?
func kubectlCommand(text string) bool {
	w := splitWS(jsTrim(text))
	next := ""
	if len(w) > 1 {
		next = w[1]
	}
	return w[0] == "kubectl" && (strings.HasPrefix(next, "-") || kubectlSubcommands[next])
}

// splitJoined cuts a line holding several steps joined by " | " (the command, then another command
// or a prose step) where an unquoted, un-backticked `|` is followed by kubectl/helm/flux or a step
// marker. Piping one kubectl into another runs both and shows only the last one's output, so even an
// all-read line is wrong to paste joined.
func splitJoined(line string) []string {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '|' && at(line, i+1) != '|' && at(line, i-1) != '|':
			rest := trimStartJS(line[i+1:])
			if !leadingTool.MatchString(rest) && !step.MatchString(rest) {
				continue
			}
			if head := trimEndJS(line[:i]); head != "" {
				return append([]string{head}, splitJoined(rest)...)
			}
			return splitJoined(rest)
		}
	}
	return []string{line}
}

// kubectlSpans is JS matchAll(/\bkubectl\b(?:(?!\bkubectl\b)[^`\n])*/g): from each `kubectl` word up
// to the next kubectl word, backtick or newline.
func kubectlSpans(line string) []string {
	var out []string
	for i := 0; i < len(line); {
		if !kubectlAt(line, i) {
			i++
			continue
		}
		j := i + len("kubectl")
		for j < len(line) && line[j] != '`' && line[j] != '\n' && !kubectlAt(line, j) {
			j++
		}
		out = append(out, line[i:j])
		i = j
	}
	return out
}

// kubectlAt is `\bkubectl\b` at byte i.
func kubectlAt(s string, i int) bool {
	end := i + len("kubectl")
	return strings.HasPrefix(s[i:], "kubectl") && (i == 0 || !isWordByte(s[i-1])) && (end == len(s) || !isWordByte(s[end]))
}

// commandsInProse: outside a fence, every `kubectl …` up to the next kubectl or backtick, plus
// backticked helm/flux spans and backticked host commands. A trailing " | " is the separator before
// the next one, not a pipe into nothing.
func commandsInProse(line string) []string {
	var out []string
	for _, k := range kubectlSpans(line) {
		k = strings.TrimRightFunc(k, func(r rune) bool { return r == '|' || jsstr.IsSpace(r) })
		if kubectlCommand(k) {
			out = append(out, k)
		}
	}
	for _, m := range helmFluxSpan.FindAllStringSubmatch(line, -1) {
		out = append(out, m[1])
	}
	for _, m := range anySpan.FindAllStringSubmatch(line, -1) {
		if h := jsTrim(m[1]); startsWithHostCommand(h) {
			out = append(out, h)
		}
	}
	return out
}

// Where the Runbook's body sits in the text, located the way the Slack card will read it.
type location struct{ heading, start, end int }

var headingRE = regexp.MustCompile(`\A[ \t]*\*[^*\n]*` + ci(runbookLabel) + `[^*\n]*\*[ \t]*(?:[\n\r\x{2028}\x{2029}]|\z)`)

// headingIndex is JS text.search(/^[ \t]*\*[^*\n]*Runbook[^*\n]*\*[ \t]*$/im): `^` and `$` in a
// multiline JS regex also break at \r, U+2028 and U+2029.
func headingIndex(text string) int {
	for start := 0; start <= len(text); {
		if headingRE.MatchString(text[start:]) {
			return start
		}
		j := strings.IndexAny(text[start:], "\n\r  ")
		if j < 0 {
			return -1
		}
		_, w := utf8.DecodeRuneInString(text[start+j:])
		start += j + w
	}
	return -1
}

func locate(text string) (location, bool) {
	body := rcatext.Section(text, runbookLabel)
	heading := headingIndex(text)
	if body == "" || heading < 0 {
		return location{}, false
	}
	i := strings.Index(text[heading:], body)
	if i < 0 {
		return location{}, false
	}
	start := heading + i
	return location{heading, start, start + len(body)}, true
}

// classify decides one Runbook line (backticked fences already seen by the caller): bad means drop.
func classify(line, content string, fenced bool) bool {
	if m := toolWord.FindStringSubmatch(content); m != nil && (m[1] != "kubectl" || kubectlCommand(content)) {
		return !ReadOnlyCommand(content)
	}
	// Fenced: a command, read only if it is one of the reads (host reads included), so `curl … | sh`
	// cannot pass as prose. A step line is exempt — a stray opener once put a Fix and a Confirm step
	// "inside" a fence the model never meant to open.
	if fenced && content != "" && !strings.HasPrefix(content, "#") && !step.MatchString(content) {
		return !ReadOnlyCommand(content)
	}
	// Unfenced, a line that STARTS with a host command is that command (`sudo systemctl restart …`).
	if startsWithHostCommand(content) {
		return !ReadOnlyCommand(content)
	}
	for _, c := range commandsInProse(line) {
		if !ReadOnlyCommand(c) {
			return true
		}
	}
	return false
}

// StripMutatingCommands drops every Runbook line that is not a read, keeping fences balanced, and
// says which it dropped. A joined line that was split is rewritten even when nothing was dropped.
func StripMutatingCommands(answer string) (text string, dropped []string) {
	at, ok := locate(answer)
	if !ok {
		return answer, nil
	}
	lines := strings.Split(answer[at.start:at.end], "\n")
	var separated []string
	for _, l := range lines {
		separated = append(separated, splitJoined(l)...)
	}
	inFence := false
	var kept []string
	for _, line := range separated {
		// Only a line that is NOTHING but a marker may carry a language tag ("```bash"): anywhere
		// else the word after ``` is content (bench-a02 wrote "```kubectl describe …```").
		if markerOnly.MatchString(line) {
			inFence = !inFence
			kept = append(kept, line)
			continue
		}
		fences := strings.Count(line, "```")
		fenced := inFence || fences > 0
		if fences%2 == 1 {
			inFence = !inFence
		}
		content := dollarPrompt.ReplaceAllString(jsTrim(strings.ReplaceAll(line, "```", "")), "")
		if !classify(line, content, fenced) {
			kept = append(kept, line)
			continue
		}
		dropped = append(dropped, jsTrim(line))
		if fences%2 == 1 {
			kept = append(kept, "```") // keep the fences balanced
		}
	}
	body := blankRuns.ReplaceAllString(emptyFence.ReplaceAllString(strings.Join(kept, "\n"), ""), "\n\n")
	if len(dropped) == 0 && len(separated) == len(lines) {
		return answer, dropped
	}
	return answer[:at.start] + body + answer[at.end:], dropped
}

// WithoutRunbook is the RCA without its Runbook, for the proposal step: the Runbook sits right after
// Recommended Actions and would push Root Cause and Evidence out of the head+tail window, and holds
// nothing a proposal can use.
func WithoutRunbook(rca string) string {
	at, ok := locate(rca)
	if !ok {
		return rca
	}
	return blankRuns.ReplaceAllString(rca[:at.heading]+rca[at.end:], "\n\n")
}
