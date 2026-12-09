package guards

import (
	"regexp"
	"strings"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// NotExecutedNotice is what Slack gets when the fabrication was the entire reply.
const NotExecutedNotice = "*Nothing has been executed.* This agent cannot run a change on its own — an approval card is " +
	"posted after the reply, and a human clicks it. The reply that stood here claimed the action had " +
	"already run, which was not true, so it was removed."

var (
	// NOTE_LINE /^[ \t]*[*_`]*\[system note\][*_`]*.*$/gim, per line: `.*` runs to the line's end.
	noteLineRE = regexp.MustCompile(ci(`\A[ \t]*[*_` + bt + `]*\[system note\][*_` + bt + `]*` + nl4 + `*`))
	trailWS    = regexp.MustCompile(`[ \t]+\n`)
	noteBlanks = regexp.MustCompile(`\n{3,}`)
)

// StripFabricatedNote removes every `[system note]` line the model wrote (that marker is the
// system's voice). An emptied reply becomes NotExecutedNotice, never the false claim.
func StripFabricatedNote(reply string) (string, int) {
	var b strings.Builder
	dropped, last := 0, 0
	for _, st := range lineStarts(reply) {
		if st < last {
			continue
		}
		if m := noteLineRE.FindStringIndex(reply[st:]); m != nil {
			dropped++
			b.WriteString(reply[last:st])
			last = st + m[1]
		}
	}
	if dropped == 0 {
		return reply, 0
	}
	b.WriteString(reply[last:])
	tidy := jsTrim(noteBlanks.ReplaceAllString(trailWS.ReplaceAllString(b.String(), "\n"), "\n\n"))
	if tidy == "" {
		tidy = NotExecutedNotice
	}
	return tidy, dropped
}

// HistoryContent is a model reply as thread memory keeps it: every text block scrubbed, everything
// else (tool_use above all: the other half of a tool_result pair) as is. A clean reply comes back
// as the very same slice.
func HistoryContent(blocks []wire.ContentBlock) ([]wire.ContentBlock, int) {
	var out []wire.ContentBlock
	dropped := 0
	for i, b := range blocks {
		if b.Type != "text" || b.Text == "" {
			continue
		}
		text, d := StripFabricatedNote(b.Text)
		if d == 0 {
			continue
		}
		if out == nil {
			out = append([]wire.ContentBlock(nil), blocks...)
		}
		out[i].Text = text
		dropped += d
	}
	if dropped == 0 {
		return blocks, 0
	}
	return out, dropped
}
