package budget

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/llm"
)

// MaxToolResultChars is ~2.7k tokens per tool result, in UTF-16 units.
const MaxToolResultChars = 8000

const minRun = 3

func truncationNotice(remaining int) string {
	return fmt.Sprintf("\n...[truncated %d chars]...\n", remaining)
}

// What makes two log lines "the same line": everything but the clock and the counters.
var (
	timestampRE = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?`)
	digitRunRE  = regexp.MustCompile(`\d{2,}`)
)

func normalize(line string) string {
	return digitRunRE.ReplaceAllString(timestampRE.ReplaceAllString(line, "<ts>"), "<n>")
}

// collapseRuns folds only CONSECUTIVE runs: the same error at 14:02 and again at 14:31, with a
// recovery in between, is the signal, and a global dedupe would merge the two phases.
func collapseRuns(content string) string {
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); {
		key := normalize(lines[i])
		j := i + 1
		for j < len(lines) && normalize(lines[j]) == key {
			j++
		}
		out = append(out, lines[i])
		if run := j - i; run >= minRun {
			out = append(out, fmt.Sprintf("... ×%d more like this", run-1))
		} else {
			out = append(out, lines[i+1:j]...)
		}
		i = j
	}
	return strings.Join(out, "\n")
}

// CompactToolResult compacts one tool result at INGEST, so the compacted form is what reaches
// Redis and the raw output is not recoverable: the deliberate trade is not storing full raw
// results for every investigation. Under the cap it is returned untouched.
//
// Over it: runs collapse, and if that is not enough the head AND tail survive (logs are
// chronological, the latest lines live at the end). The notice sits INSIDE the cap: its length
// comes out of the two halves. Where JS would cut between a surrogate pair, the cut lands before
// it (jsstr), so the result is up to one unit shorter and the printed count is the true one.
func CompactToolResult(content string) string {
	if jsstr.Len16(content) <= MaxToolResultChars {
		return content
	}
	collapsed := collapseRuns(content)
	n := jsstr.Len16(collapsed)
	if n <= MaxToolResultChars {
		return collapsed
	}
	// n bounds the dropped count and so the notice's digits: one pass is enough.
	half := (MaxToolResultChars - jsstr.Len16(truncationNotice(n))) / 2
	head, tail := jsstr.Cut16(collapsed, half), jsstr.Tail16(collapsed, half)
	return head + truncationNotice(n-jsstr.Len16(head)-jsstr.Len16(tail)) + tail
}

// SanitizeContentBlocks compacts every tool_result and leaves the other blocks alone. The input
// is not modified.
func SanitizeContentBlocks(blocks []llm.ContentBlock) []llm.ContentBlock {
	out := make([]llm.ContentBlock, len(blocks))
	for i, b := range blocks {
		if b.Type == "tool_result" {
			b.Content = CompactToolResult(b.Content)
		}
		out[i] = b
	}
	return out
}
