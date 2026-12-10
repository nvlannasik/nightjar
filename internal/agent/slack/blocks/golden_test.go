package blocks

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/golden.json is what the TS builders (buildRcaBlocks, toMrkdwn, splitForSlack,
// formatDuration, formatRunFooter, leaksRcaStructure) produced, by running the TS code over the six
// replay answers plus the severity-drift, hard-break and escaping fixtures. It was generated with
// the table builders stubbed out (rca-tables.ts is the next task's), so a card holds the bullet
// list for Evidence and Actions. Never edited by hand.
type golden struct {
	Cases []struct {
		Name, Answer, Footer, Cluster string
		Blocks                        json.RawMessage
	}
	Mrkdwn []struct{ In, Out string }
	Split  []struct {
		In  string
		Max *int
		Out []string
	}
	Duration []struct {
		In  float64
		Out string
	}
	Footer []struct {
		In struct {
			DurationMs                                int64
			Rounds, ToolCalls                         int
			Model, Backend, Route, Descended, Cluster string
			ViaBridge                                 bool
		}
		Out string
	}
	Leaks []struct {
		In  string
		Out bool
	}
}

func load(t *testing.T) golden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestRcaCardEqualsTS(t *testing.T) {
	g := load(t)
	if len(g.Cases) < 30 {
		t.Fatalf("golden shrank to %d cases", len(g.Cases))
	}
	for _, c := range g.Cases {
		got, err := JSON(RcaCard(c.Answer, c.Footer, c.Cluster))
		if err != nil {
			t.Fatal(err)
		}
		if got != string(c.Blocks) {
			t.Errorf("%s: card differs from TS\n got  %.300s\n want %.300s", c.Name, got, c.Blocks)
		}
	}
}

func TestTextHelpersEqualTS(t *testing.T) {
	g := load(t)
	for _, c := range g.Mrkdwn {
		if got := ToMrkdwn(c.In); got != c.Out {
			t.Errorf("ToMrkdwn(%q) = %q, want %q", c.In, got, c.Out)
		}
	}
	for _, c := range g.Split {
		max := SlackMaxChars
		if c.Max != nil {
			max = *c.Max
		}
		got := SplitForSlack(c.In, max)
		if len(got) != len(c.Out) {
			t.Errorf("SplitForSlack(%.30q, %d): %d chunks, want %d", c.In, max, len(got), len(c.Out))
			continue
		}
		for i := range got {
			if got[i] != c.Out[i] {
				t.Errorf("SplitForSlack(%.30q, %d) chunk %d differs", c.In, max, i)
			}
		}
	}
	for _, c := range g.Duration {
		if got := FormatDuration(c.In); got != c.Out {
			t.Errorf("FormatDuration(%v) = %q, want %q", c.In, got, c.Out)
		}
	}
	for _, c := range g.Footer {
		if got := FormatRunFooter(RunFooter(c.In)); got != c.Out {
			t.Errorf("FormatRunFooter(%+v) = %q, want %q", c.In, got, c.Out)
		}
	}
	for _, c := range g.Leaks {
		if got := LeaksRcaStructure(c.In); got != c.Out {
			t.Errorf("LeaksRcaStructure(%.40q) = %v, want %v", c.In, got, c.Out)
		}
	}
}
