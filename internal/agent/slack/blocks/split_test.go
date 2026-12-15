package blocks

import (
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// One fenced line longer than the limit (a single-line ConfigMap value in an orphan backup) used to
// reopen as "```\n"+line forever: the CPU spun and chunks grew until the pod OOMed.
func TestSplitLongFencedLineTerminates(t *testing.T) {
	for _, open := range []string{"```\n", "```yaml\n"} {
		text := "backup:\n" + open + strings.Repeat("x", 5000) + "\n```\nend"
		done := make(chan []string, 1)
		go func() { done <- SplitForSlack(text, SlackMaxChars) }()
		var chunks []string
		select {
		case chunks = <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%q: SplitForSlack did not return", open)
		}
		if len(chunks) < 2 || len(chunks) > 4 {
			t.Fatalf("%q: %d chunks", open, len(chunks))
		}
		total := 0
		for i, c := range chunks {
			if n := jsstr.Len16(c); n > SlackMaxChars+4 {
				t.Errorf("%q: chunk %d is %d units", open, i, n)
			}
			if strings.Count(c, "```")%2 != 0 {
				t.Errorf("%q: chunk %d has unbalanced fences", open, i)
			}
			total += strings.Count(c, "x")
		}
		if total != 5000 {
			t.Errorf("%q: %d of the line's 5000 chars survive", open, total)
		}
	}
}
