package blocks

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

var (
	kindRE       = regexp.MustCompile(`\b(Deployment|StatefulSet|DaemonSet|CronJob)\b`)
	navHeadingRE = regexp.MustCompile(`^[` + ws + `]*(?:\*{1,2}|_)[^\n]+?(?:\*{1,2}|_):?[` + ws + `]*$`)
	nameRE       = regexp.MustCompile("`[^`]+`")
	blanks       = regexp.MustCompile(`\n{3,}`)
	wlNameRE     = regexp.MustCompile(`^\S+ (\S+) —`)
)

// isBullet is /^\s*([•\-]|\*(?=\s))\s*/.test(line): RE2 has no lookahead.
func isBullet(line string) bool {
	l := strings.TrimLeftFunc(line, jsstr.IsSpace)
	if strings.HasPrefix(l, "•") || strings.HasPrefix(l, "-") {
		return true
	}
	if rest, ok := strings.CutPrefix(l, "*"); ok && rest != "" {
		r := []rune(rest)[0]
		return jsstr.IsSpace(r)
	}
	return false
}

func hasDugaan(s string) bool { return strings.Contains(jsstr.LowerASCII(s), "dugaan") }

func indentOf(l string) int {
	return jsstr.Len16(l) - jsstr.Len16(strings.TrimLeftFunc(l, jsstr.IsSpace))
}

// namespaceFacts: the hosts, ports, images and schedules the tables already say, and the workload
// names a restating bullet would carry.
func namespaceFacts(n invNamespace) (facts, names []string) {
	facts = append(facts, n.Hosts...)
	for _, i := range n.Ingresses {
		facts = append(facts, i.Hosts...)
	}
	var svcs []invService
	_ = unmarshalLoose(n.Services, &svcs)
	for _, s := range svcs {
		for _, p := range s.Ports {
			facts = append(facts, strings.SplitN(p, "→", 2)[0])
		}
	}
	for _, w := range n.Workloads {
		var s string
		if unmarshalLoose(w, &s) == nil {
			if m := wlNameRE.FindStringSubmatch(s); m != nil {
				names = append(names, m[1])
			}
			continue
		}
		var d detailWorkload
		_ = unmarshalLoose(w, &d)
		names = append(names, d.Name)
		facts = append(facts, d.Images...)
		if d.Schedule != "" {
			facts = append(facts, d.Schedule)
		}
	}
	return facts, names
}

func inventoryFacts(raw string) (facts, names []string, ok bool) {
	inv, ok := parseInventory(raw)
	for _, n := range inv.Namespaces {
		f, nm := namespaceFacts(n)
		facts, names = append(facts, f...), append(names, nm...)
	}
	return facts, names, ok
}

func anyOf(ss []string, f func(string) bool) bool {
	for _, s := range ss {
		if f(s) {
			return true
		}
	}
	return false
}

// restated marks the lines that repeat what the tables say. Anything under or about *Dugaan fungsi*
// is kept whole, it is the part only the model writes.
func restated(lines, facts, names, extraFacts []string) []bool {
	drop := make([]bool, len(lines))
	inDugaan := false
	for i, line := range lines {
		t := jsstr.Trim(line)
		if navHeadingRE.MatchString(t) {
			inDugaan = hasDugaan(t)
		}
		if inDugaan || hasDugaan(t) {
			continue
		}
		bare := strings.ReplaceAll(line, "`", "")
		drop[i] = strings.HasPrefix(t, "|") ||
			anyOf(facts, func(f string) bool { return f != "" && strings.Contains(line, f) }) ||
			anyOf(extraFacts, func(f string) bool { return f != "" && strings.Contains(bare, f) }) ||
			isBullet(line) && kindRE.MatchString(t) && anyOf(names, func(n string) bool { return strings.Contains(t, n) })
	}
	return drop
}

// dropEmptyLeadIns drops the lead-ins and headings whose content was all dropped: "Workloads:", "*Detail*".
func dropEmptyLeadIns(lines []string, drop []bool) {
	nextKept := func(i int) int { return nextLine(lines, i, func(j int) bool { return !drop[j] }) }
	nextAny := func(i int) int { return nextLine(lines, i, func(int) bool { return true }) }
	for i := len(lines) - 1; i >= 0; i-- {
		t := jsstr.Trim(lines[i])
		if t == "" || drop[i] || hasDugaan(t) {
			continue
		}
		if a := nextAny(i); strings.HasSuffix(t, ":") && a >= 0 && drop[a] {
			drop[i] = true
		} else if navHeadingRE.MatchString(t) {
			if k := nextKept(i); k < 0 || navHeadingRE.MatchString(jsstr.Trim(lines[k])) {
				drop[i] = true
			}
		}
	}
}

// StripRepeatedInventory is stripRepeatedInventory: the model's reply with what the tables already
// say removed (bench 2026-10-07: 4 of 6 replies restated the inventory under the tables, one as a
// markdown table, raw pipes in Slack). extraFacts are the flow rows and file:line strings, compared
// without backticks. Line-level heuristics: a restatement that names neither a fact nor a kind
// survives, harmless.
func StripRepeatedInventory(reply, raw string, extraFacts ...string) string {
	facts, names, ok := inventoryFacts(raw)
	if !ok {
		return reply
	}
	lines := strings.Split(reply, "\n")
	drop := restated(lines, facts, names, extraFacts)
	keepNested(lines, drop)
	dropEmptyLeadIns(lines, drop)
	var kept []string
	for i, l := range lines {
		if !drop[i] {
			kept = append(kept, l)
		}
	}
	return jsstr.Trim(blanks.ReplaceAllString(strings.Join(kept, "\n"), "\n\n"))
}

func nextLine(lines []string, i int, ok func(int) bool) int {
	for j := i + 1; j < len(lines); j++ {
		if jsstr.Trim(lines[j]) != "" && ok(j) {
			return j
		}
	}
	return -1
}

// keepNested: a dropped bullet with a kept guess nested under it keeps its name, or the guess names
// nothing. Mutates lines and drop in order, as the TS does.
func keepNested(lines []string, drop []bool) {
	kept := map[int]string{}
	for i, line := range lines {
		if !drop[i] || !isBullet(line) {
			continue
		}
		for j := i + 1; j < len(lines) && (jsstr.Trim(lines[j]) == "" || indentOf(lines[j]) > indentOf(line)); j++ {
			if jsstr.Trim(lines[j]) != "" && !drop[j] {
				if name := nameRE.FindString(line); name != "" {
					kept[i] = line[:len(line)-len(strings.TrimLeftFunc(line, jsstr.IsSpace))] + "• " + name
					drop[i] = false
				}
				break
			}
		}
	}
	for i, l := range kept {
		lines[i] = l
	}
}

// unmarshalLoose decodes what it can: a field of the wrong type is the TS's undefined, not an error.
func unmarshalLoose(raw []byte, v any) error {
	if len(raw) == 0 {
		return errEmpty
	}
	return json.Unmarshal(raw, v)
}

var errEmpty = errors.New("empty")
