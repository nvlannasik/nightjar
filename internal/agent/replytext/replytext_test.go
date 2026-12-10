package replytext

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/golden.json is what TS dropCardPromises and answerAsksForInput returned for the same
// inputs (a scratch generator over the real module, never committed). Never edited by hand.
func TestEqualsTS(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Drop []struct {
			In  string
			Out struct {
				Text    string
				Dropped int
			}
		}
		Ask []struct {
			In  string
			Out *string
		}
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Drop) != 15 || len(g.Ask) != 12 {
		t.Fatalf("golden has %d drop and %d ask cases, want 15 and 12", len(g.Drop), len(g.Ask))
	}
	for i, c := range g.Drop {
		if text, n := DropCardPromises(c.In); text != c.Out.Text || n != c.Out.Dropped {
			t.Errorf("drop %d (%.40q): got (%q, %d), want (%q, %d)", i, c.In, text, n, c.Out.Text, c.Out.Dropped)
		}
	}
	for i, c := range g.Ask {
		got, ok := AnswerAsksForInput(c.In)
		if ok != (c.Out != nil) || (ok && got != *c.Out) {
			t.Errorf("ask %d (%.40q): got (%q, %v), want %v", i, c.In, got, ok, c.Out)
		}
	}
}
