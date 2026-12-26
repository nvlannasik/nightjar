package rcatext

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// A heading is a line that is only `*…*`, as the template writes it; its WHOLE title must be one of the template's.
	headingLineRE = regexp.MustCompile(`\A[ \t]*\*([^*\n]+)\*[ \t]*\z`)
	// a label (severity, confidence), a colon and a level near it; what stands before the label is checked apart
	labelLevelRE = regexp.MustCompile(ci(`\b(?:severity|confidence)\b[\s*_` + "`" + `]*:[^\p{L}\p{N}\n]*(?:critical|high|medium|low)\b`))
	levelOnlyRE  = regexp.MustCompile(ci(`\A[^\p{L}\p{N}]*(?:critical|high|medium|low)[^\p{L}\p{N}]*\z`))
	bracketRE    = regexp.MustCompile(`\[[^\]\n]*\]`)
	// confidenceLevelRE is guards.confidenceRE (that package imports this one): the level the guard compares.
	confidenceLevelRE = regexp.MustCompile(ci(`confidence(?:` + sp + `+level)?[^a-zA-Z\n]{0,10}[:` + "`" + `]` + sp + `*(?:[` + "`" + `*]` + sp + `*){0,2}\[?(high|medium|low)\]?\b`))
	templateTitles    = map[string]bool{"tl;dr": true, "impact if unresolved": true, "impact if nothing is done": true,
		"recommended actions": true, "runbook": true, "evidence": true, "ruled out": true}
)

// StripPreface removes what a model wrote before its report: the text before the first line that is the
// severity line or a heading of the template, when the text is a report (a Root Cause heading line stands after
// such a first line). Lines that start with ⚠ (the agent's own notices) stay, in order, in front of the report.
// A fenced block before the report goes with the rest. Everything from the first line on is returned byte for
// byte; a text that is no report, or that starts with its report, comes back as it was. cut is how many
// characters went (the notices that stay are not counted). One pass over the lines.
func StripPreface(text string) (out string, cut int) {
	first, notes, held := reportStart(text)
	if first <= 0 || held || strings.TrimSpace(text[:first]) == "" {
		return text, 0
	}
	out = text[first:]
	if len(notes) > 0 {
		// an empty line between: a reader takes a notice up to the next empty line
		out = strings.Join(notes, "\n") + "\n\n" + out
	}
	if !sameReading(text, out) {
		return text, 0 // when in doubt nothing is cut
	}
	return out, utf8.RuneCountInString(text) - utf8.RuneCountInString(out)
}

// sameReading is whether the cut left everything the agent reads from a report as it was: severity, confidence,
// the Root Cause section, (reportStart has found the Root Cause heading line).
func sameReading(before, after string) bool {
	return ParseSeverity(before) == ParseSeverity(after) && confidenceOf(before) == confidenceOf(after) &&
		Section(before, "Root Cause") == Section(after, "Root Cause")
}

func confidenceOf(text string) string {
	if m := confidenceLevelRE.FindStringSubmatch(Units(text)); m != nil {
		return strings.ToLower(m[1])
	}
	return ""
}

// reportStart is where the report begins (the first severity or template heading line outside a fence) and the
// notices before it, and whether a fenced line before it looks like a report line; -1 when the text is no report: no Root Cause heading line after that first line, or the Root
// Cause heading comes first.
func reportStart(text string) (first int, notes []string, held bool) {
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
			case strings.HasPrefix(strings.TrimLeft(line, " \t"), "⚠"):
				pending = append(pending, line)
			case kind == 2 && first < 0:
				return -1, nil, false
			case kind == 2:
				return first, notes, held
			case kind == 1 && first < 0:
				first, notes = pos, pending
			}
		} else if first < 0 && !held && !strings.HasPrefix(strings.TrimLeft(line, " \t"), "⚠") {
			// a fence the talk never closes turns inside and outside around: what goes must hold no report line
			held = lineKind(line) != 0
		}
		pos = next
	}
	return -1, nil, false
}

// lineKind is 2 for the Root Cause heading line, 1 for a line that starts a report (a heading of the template,
// a label with a level, a line of only marks and a level), 0 else.
func lineKind(line string) int {
	if m := headingLineRE.FindStringSubmatch(line); m != nil {
		title := strings.ToLower(strings.TrimRight(strings.TrimLeftFunc(m[1], func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), ": \t"))
		switch {
		case title == "root cause":
			return 2
		case templateTitles[title]:
			return 1
		}
	}
	if levelOnlyRE.MatchString(line) {
		return 1
	}
	if loc := labelLevelRE.FindStringIndex(line); loc != nil && wordsIn(bracketRE.ReplaceAllString(line[:loc[0]], "")) <= 2 {
		return 1
	}
	return 0
}

// wordsIn counts the runs of letters.
func wordsIn(s string) int {
	return len(strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) }))
}
