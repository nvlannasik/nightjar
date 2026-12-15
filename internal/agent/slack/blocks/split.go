package blocks

import (
	"strings"
	"unicode/utf8"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// SlackMaxChars: Slack hard-splits messages past ~4000 characters, which breaks ``` fences (the
// continuation renders as raw text), so we split first, under that point.
const SlackMaxChars = 3800

// SplitForSlack is splitForSlack: ToMrkdwn, then cut at newline boundaries under limit UTF-16 units
// and re-balance fences so every chunk renders. Divergence (recorded in jsstr.Cut16): where JS would
// cut between the halves of a surrogate pair, the cut falls before the pair.
func SplitForSlack(text string, limit int) []string {
	text = ToMrkdwn(text)
	if jsstr.Len16(text) <= limit {
		return []string{text}
	}
	var chunks []string
	rest := text
	for jsstr.Len16(rest) > limit {
		// the last newline at index <= limit, so lines stay intact; none (or index 0): cut at limit.
		// A chunk that would be only a reopened fence is cut at limit too: else the rest never shrinks
		// (TS loops forever here; fixed in Go only).
		head := jsstr.Cut16(rest, limit+1)
		cut := strings.LastIndex(head, "\n")
		var chunk string
		if cut > 0 && rest[:cut] != "```" {
			chunk, rest = rest[:cut], strings.TrimPrefix(rest[cut:], "\n")
		} else {
			chunk = jsstr.Cut16(rest, limit)
			if chunk == "" { // limit smaller than one rune: take the rune, never loop
				_, w := utf8.DecodeRuneInString(rest)
				chunk = rest[:w]
			}
			rest = strings.TrimPrefix(rest[len(chunk):], "\n")
		}
		// odd number of ``` = the chunk ends inside an open code block: close it here, reopen in the rest
		if strings.Count(chunk, "```")%2 == 1 {
			chunk += "\n```"
			rest = "```\n" + rest
		}
		chunks = append(chunks, chunk)
	}
	if rest != "" {
		chunks = append(chunks, rest)
	}
	return chunks
}
