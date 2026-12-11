package gates

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/changes"
)

type goldenRB struct {
	TLs      map[string]*changes.ChangeTimeline
	Rollback []struct {
		Proposal map[string]any
		Action   string
		TL       string
		Out      *string
	}
	Stale []struct {
		Action string
		Params map[string]any
		TL     string
		Dry    string
		Out    *string
		From   *float64
	}
	From []struct {
		Dry string
		Out *float64
	}
	Summary []struct {
		Raw string
		Err bool
		Out *string
	}
	SpecChanges []struct {
		Key, Name string
		Out       []string
	}
}

func loadRB(t *testing.T) goldenRB {
	t.Helper()
	b, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldenRB
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func undoProposal(action string, params map[string]any) Proposal {
	return Proposal{Action: action, ToolParams: params}
}

func TestGoldenRollback(t *testing.T) {
	g := loadRB(t)
	count(t, "tls", len(g.TLs), 25)
	count(t, "rollback", len(g.Rollback), 556)
	for i, c := range g.Rollback {
		if got := RollbackRefusal(undoProposal(c.Action, c.Proposal), g.TLs[c.TL]); got != want(c.Out) {
			t.Fatalf("rollback #%d %s %v:\n got %q\nwant %q", i, c.TL, c.Proposal, got, want(c.Out))
		}
	}
	count(t, "specChanges", len(g.SpecChanges), 75)
	for i, c := range g.SpecChanges {
		var got []string
		for _, ch := range SpecChangesOf(g.TLs[c.Key], c.Name) {
			got = append(got, ch.Revision+"|"+ch.At)
		}
		if len(got) != len(c.Out) {
			t.Fatalf("specChanges #%d %s/%s: got %v want %v", i, c.Key, c.Name, got, c.Out)
		}
		for j := range got {
			if got[j] != c.Out[j] {
				t.Fatalf("specChanges #%d %s/%s: got %v want %v", i, c.Key, c.Name, got, c.Out)
			}
		}
	}
}

func TestGoldenStale(t *testing.T) {
	g := loadRB(t)
	count(t, "stale", len(g.Stale), 828)
	for i, c := range g.Stale {
		if got := StaleRollbackRefusal(undoProposal(c.Action, c.Params), g.TLs[c.TL], c.Dry); got != want(c.Out) {
			t.Fatalf("stale #%d %s %q:\n got %q\nwant %q", i, c.TL, c.Dry, got, want(c.Out))
		}
	}
	count(t, "from", len(g.From), 33)
	for i, c := range g.From {
		n, ok := RolloutFromRevision(c.Dry)
		integral := c.Out != nil && *c.Out == float64(int(*c.Out)) && *c.Out < 1<<53 && *c.Out > -(1<<53)
		if ok != integral || (ok && float64(n) != *c.Out) {
			t.Fatalf("from #%d %q: got (%d,%v) want %v", i, c.Dry, n, ok, c.Out)
		}
	}
}

func TestGoldenSummary(t *testing.T) {
	g := loadRB(t)
	count(t, "summary", len(g.Summary), 25)
	for i, c := range g.Summary {
		got, err := RollbackDryRunSummary(c.Raw)
		if (err != nil) != c.Err || got != want(c.Out) {
			t.Fatalf("summary #%d %q:\n got %q err=%v\nwant %q err=%v", i, c.Raw, got, err, want(c.Out), c.Err)
		}
	}
}

func TestGoldenFromKeepsFractions(t *testing.T) {
	// 4.5 is a number to TS, so the stale gate compares it; RolloutFromRevision cannot return it as int.
	if _, ok := RolloutFromRevision(`{"fromRevision":4.5}`); ok {
		t.Fatal("a fractional revision is not an int")
	}
}
