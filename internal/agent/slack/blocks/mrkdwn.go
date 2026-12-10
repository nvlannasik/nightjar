package blocks

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Slack mrkdwn is not Markdown, and the model writes Markdown. Both conversions run OUTSIDE code
// fences only, so log excerpts and YAML in ``` blocks are never rewritten.
//
// `**bold**` becomes `*bold*` (Slack renders the double form literally). `### Heading` becomes
// `*Heading*`: Slack has no headings at all, so three hashes reach the reader as three hashes.
// Line-anchored, so a mid-sentence `#` and `#1` are untouched. Known ceiling (as in TS): a bare
// `# comment` line of shell or YAML OUTSIDE a fence becomes bold; the prompt says to fence that.
var (
	boldRE    = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	headingRE = regexp.MustCompile(`^[ \t]*#{1,6}[ \t]+(.+?)[ \t]*#*[ \t]*$`)
)

// isLineEnd is a JS line terminator, which is what `^`, `$` and `.` of /gm see.
func isLineEnd(r rune) bool { return r == '\n' || r == '\r' || r == ' ' || r == ' ' }

// headings is MD_HEADING over /gm, done line by line: Go's (?m) knows only \n, JS's also \r, U+2028
// and U+2029, and `.` must not cross any of them.
func headings(seg string) string {
	var b strings.Builder
	for len(seg) > 0 {
		end := strings.IndexFunc(seg, isLineEnd)
		line, rest := seg, ""
		if end >= 0 {
			line, rest = seg[:end], seg[end:]
		}
		if m := headingRE.FindStringSubmatch(line); m != nil {
			line = "*" + jsstr.Trim(strings.ReplaceAll(m[1], "*", "")) + "*"
		}
		b.WriteString(line)
		if end < 0 {
			break
		}
		_, w := utf8.DecodeRuneInString(rest)
		b.WriteString(rest[:w])
		seg = rest[w:]
	}
	return b.String()
}

// ToMrkdwn is toMrkdwn. Asterisks inside a heading title are dropped rather than nested: `*a *b* c*`
// closes the span early in Slack and the rest of the line loses its formatting.
func ToMrkdwn(text string) string {
	segs := strings.Split(text, "```")
	for i := 0; i < len(segs); i += 2 {
		segs[i] = headings(boldRE.ReplaceAllString(segs[i], "*${1}*"))
	}
	return strings.Join(segs, "```")
}
