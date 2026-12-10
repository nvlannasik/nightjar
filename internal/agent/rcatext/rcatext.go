// Package rcatext reads the RCA answer text: the severity line, a section by heading, whether an
// answer wants the RCA card at all, and the root-cause excerpt. A leaf package (it imports nothing
// from internal/agent) because the guards, the loop, the Slack card and the incident store all
// read the same text and must read it the same way. Ports of utils/slack/blocks.ts and
// agent/incidents parseSeverity / extractRootCause; the patterns keep JS semantics.
package rcatext

import (
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

const sp = "[" + jsstr.SpaceClass + "]"

var ci = jsstr.CaseFoldASCII

// SeverityPattern is SEVERITY_PATTERN: the severity line tolerant of the markup the model drifts
// into. Group 1 is the level. The optional emoji prefix only moves the start of a match, so it is
// dropped; the JS lookahead `(?![|\w])` after an optional `]` becomes a consuming tail. The
// `{0,10}` window counts UTF-16 units in JS, so match it against Units(text), never the raw text.
// The colon stays required: it is what separates the label from prose like "severity is high".
var SeverityPattern = regexp.MustCompile(ci(`severity[^a-zA-Z\n]{0,10}[:` + "`" + `]` + sp + `*[` + "`" + `*]?` + sp + `*\[?(critical|high|medium|low)(?:\]|[^|\w]|\z)`))

var (
	rootCauseRE = regexp.MustCompile(ci(`\*[^*]*Root Cause[^*]*\*`))
	// rcaHeadingRE is RCA_HEADINGS: any ONE of the template's other headings.
	rcaHeadingRE = regexp.MustCompile(ci(`\*[^*]*(?:Recommended Actions|Impact|Evidence|Ruled Out|Confidence|TL;DR)[^*]*\*`))
	// sectionBoundary is where the next heading starts: `\n *<emoji>…*`. The TS class is emoji in a
	// regex WITHOUT the u flag, so JS reads UTF-16 units: ⚡ ⚠ U+FE0F plus the high surrogates D83D
	// and D83E, which stand for every character in U+1F400–U+1FBFF (U+1FC00 up is not in the class).
	sectionBoundary = regexp.MustCompile(`\n[ \t]*\*[\x{1F400}-\x{1FBFF}\x{26A1}\x{26A0}\x{FE0F}][^*]*\*`)
	rootCauseHead   = regexp.MustCompile(ci(`\ARoot Cause`) + "[*`:" + jsstr.SpaceClass + `]*\n?`)
	rootCauseStop   = regexp.MustCompile(`[\n\r][^\n]*[📊🚫🔧⚠\x{FE0F}📈]`)
	wsRun           = regexp.MustCompile(sp + `+`)
)

// Units spells every astral rune as two BMP placeholders so a regexp window like `[^\n]{0,10}`
// counts UTF-16 units as the JS regexp does. Only for patterns that match ASCII and skip the rest.
func Units(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r >= 0x10000 }) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if r >= 0x10000 {
			b.WriteString("")
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// HasSeverity reports whether text carries a severity line.
func HasSeverity(text string) bool { return SeverityPattern.MatchString(Units(text)) }

// ExtractSection is extractSection: the body of the section whose heading contains label, from the
// heading's line to the next heading, trimmed. `[ \t]*` before the newline is not cosmetic: two
// trailing spaces are markdown's hard break, and the model writes the heading that way. The JS
// lookahead becomes "cut at the first boundary". ok is TS truthiness: the body is non-empty.
func ExtractSection(text, label string) (string, bool) {
	m := regexp.MustCompile(`\*[^*]*` + ci(regexp.QuoteMeta(label)) + `[^*]*\*[ \t]*\n`).FindStringIndex(text)
	if m == nil {
		return "", false
	}
	rest := text[m[1]:]
	if b := sectionBoundary.FindStringIndex(rest); b != nil {
		rest = rest[:b[0]]
	}
	body := jsstr.Trim(rest)
	return body, body != ""
}

// Section is ExtractSection with TS truthiness: "" when the section is absent or empty. The one copy:
// the guards and the alert path read sections through it.
func Section(text, label string) string {
	body, _ := ExtractSection(text, label)
	return body
}

// IsRCAResponse is isRcaResponse: does this answer want the RCA card? Root Cause is required, and
// the severity line or any second template heading must stand beside it, so prose that merely
// mentions a root cause is not dragged into the template.
func IsRCAResponse(text string) bool {
	return rootCauseRE.MatchString(text) && (HasSeverity(text) || rcaHeadingRE.MatchString(text))
}

// ParseSeverity is incidents parseSeverity: the level, lower-cased, or "" when not assessed.
func ParseSeverity(rca string) string {
	m := SeverityPattern.FindStringSubmatch(Units(rca))
	if m == nil {
		return ""
	}
	return jsstr.LowerASCII(strings.TrimSpace(m[1]))
}

// ExtractRootCause is incidents extractRootCause: the Root Cause text up to the next emoji header,
// whitespace collapsed and cut to 1000 UTF-16 units; "" when absent.
func ExtractRootCause(rca string) string {
	loc := regexp.MustCompile(ci(`Root Cause`)).FindStringIndex(rca)
	if loc == nil {
		return ""
	}
	rest := rca[loc[0]:]
	if h := rootCauseHead.FindStringIndex(rest); h != nil {
		rest = rest[h[1]:]
	}
	if n := rootCauseStop.FindStringIndex(rest); n != nil {
		rest = rest[:n[0]]
	}
	return jsstr.Cut16(jsstr.Trim(wsRun.ReplaceAllString(rest, " ")), 1000)
}
