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
	var notes []string
	first, fenced, rooted := -1, false, false
	var pending []string // notices seen since the last line, kept only if the cut stands
	for pos := 0; pos < len(text); {
		end := strings.IndexByte(text[pos:], '\n')
		next := len(text)
		if end >= 0 {
			end, next = pos+end, pos+end+1
		} else {
			end = len(text)
		}
		line := strings.TrimSuffix(text[pos:end], "\r")
		if strings.Count(line, "```")%2 == 1 {
			fenced = !fenced
		} else if !fenced {
			switch kind := lineKind(line); {
			case kind == 0:
				if strings.HasPrefix(strings.TrimLeft(line, " \t"), "⚠") {
					pending = append(pending, line)
				}
			case first < 0 && kind == 2:
				return text, 0 // the Root Cause heading comes first: nothing of the template stands before it
			case first < 0:
				first, notes = pos, pending
			case kind == 2:
				rooted = true
			}
			if rooted {
				break
			}
		}
		pos = next
	}
	if !rooted || first == 0 || strings.TrimSpace(text[:first]) == "" {
		return text, 0
	}
	out = text[first:]
	if len(notes) > 0 {
		out = strings.Join(notes, "\n") + "\n" + out
	}
	return out, utf8.RuneCountInString(text) - utf8.RuneCountInString(out)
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
