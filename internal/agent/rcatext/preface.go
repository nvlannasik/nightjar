package rcatext

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// A heading is a line that is only `*…*`, as the template writes it; a prose line that mentions one is not.
	headingLineRE   = regexp.MustCompile(`\A[ \t]*\*[^*\n]+\*[ \t]*\z`)
	rootCauseLineRE = regexp.MustCompile(ci(`root cause`))
	templateLineRE  = regexp.MustCompile(ci(`recommended actions|impact|evidence|ruled out|confidence|tl;dr`))
)

// StripPreface removes what a model wrote before its report: the text before the first line that is the
// severity line or a heading of the template, when the text is a report (a Root Cause heading line stands after
// such a first line). Lines that start with ⚠ (the agent's own notices) stay, in order, in front of the report.
// A fenced block before the report goes with the rest. Everything from the first line on is returned byte for
// byte; a text that is no report, or that starts with its report, comes back as it was. cut is how many
// characters went (the notices that stay are not counted). One pass over the lines.
func StripPreface(text string) (out string, cut int) {
	first, notes := reportStart(text)
	if first <= 0 || strings.TrimSpace(text[:first]) == "" {
		return text, 0
	}
	out = text[first:]
	if len(notes) > 0 {
		out = strings.Join(notes, "\n") + "\n" + out
	}
	return out, utf8.RuneCountInString(text) - utf8.RuneCountInString(out)
}

// reportStart is where the report begins (the first severity or template heading line outside a fence) and the
// notices before it; -1 when the text is no report: no Root Cause heading line after that first line, or the Root
// Cause heading comes first.
func reportStart(text string) (first int, notes []string) {
	first, fenced := -1, false
	var pending []string
	for pos := 0; pos < len(text); {
		end, next := len(text), len(text)
		if i := strings.IndexByte(text[pos:], '\n'); i >= 0 {
			end, next = pos+i, pos+i+1
		}
		line := strings.TrimSuffix(text[pos:end], "\r")
		if strings.Count(line, "```")%2 == 1 {
			fenced = !fenced
		} else if !fenced {
			switch kind := lineKind(line); {
			case kind == 0 && strings.HasPrefix(strings.TrimLeft(line, " \t"), "⚠"):
				pending = append(pending, line)
			case kind == 2 && first < 0:
				return -1, nil
			case kind == 2:
				return first, notes
			case kind == 1 && first < 0:
				first, notes = pos, pending
			}
		}
		pos = next
	}
	return -1, nil
}

// lineKind is 2 for the Root Cause heading line, 1 for the severity line or another heading of the template, 0 else.
func lineKind(line string) int {
	if headingLineRE.MatchString(line) {
		if rootCauseLineRE.MatchString(line) {
			return 2
		}
		if templateLineRE.MatchString(line) {
			return 1
		}
		return 0
	}
	if loc := SeverityPattern.FindStringIndex(Units(line)); loc != nil && !strings.ContainsFunc(Units(line)[:loc[0]], func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
		return 1
	}
	return 0
}
