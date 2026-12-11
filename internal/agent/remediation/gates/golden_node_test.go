package gates

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

type goldenNode struct {
	Parse []struct {
		Raw string
		Out *struct {
			Conditions    []struct{ Type, Status *string }
			Unschedulable bool
			Roles         []string
			Name          *string
		}
		Faults []string
	}
	NodeAction []struct {
		Action, Node, Detail string
		Asked                bool
		Out                  *string
	}
	VM []struct {
		Action, Host string
		Tools        []string
		IsNode       bool
		Out          *string
	}
	Correction []struct {
		Refused, RCA string
		Out          *string
	}
}

func loadNode(t *testing.T) goldenNode {
	t.Helper()
	b, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldenNode
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestGoldenParseNode(t *testing.T) {
	g := loadNode(t)
	count(t, "parse", len(g.Parse), 36)
	for i, c := range g.Parse {
		d, ok := ParseNodeDetail(c.Raw)
		if ok != (c.Out != nil) {
			t.Fatalf("parse #%d %q: ok=%v want %v", i, c.Raw, ok, c.Out != nil)
		}
		if !ok {
			continue
		}
		if d.Unschedulable != c.Out.Unschedulable || len(d.Conditions) != len(c.Out.Conditions) || !slices.Equal(d.Roles, c.Out.Roles) {
			t.Fatalf("parse #%d %q: got %+v want %+v", i, c.Raw, d, c.Out)
		}
		for j, cond := range d.Conditions {
			w := c.Out.Conditions[j]
			if want(cond.Type) != want(w.Type) || (cond.Type == nil) != (w.Type == nil) || (cond.Status == nil) != (w.Status == nil) || want(cond.Status) != want(w.Status) {
				t.Fatalf("parse #%d condition %d differs", i, j)
			}
		}
		if got := NodeFaults(d); !slices.Equal(got, c.Faults) {
			t.Fatalf("faults #%d %q: got %v want %v", i, c.Raw, got, c.Faults)
		}
	}
}

func TestGoldenNodeAction(t *testing.T) {
	g := loadNode(t)
	count(t, "nodeAction", len(g.NodeAction), 225)
	for i, c := range g.NodeAction {
		d, ok := ParseNodeDetail(c.Detail)
		if !ok {
			t.Fatalf("nodeAction #%d: detail unreadable", i)
		}
		if got := NodeActionRefusal(c.Action, c.Node, d, c.Asked); got != want(c.Out) {
			t.Fatalf("nodeAction #%d %s asked=%v %s:\n got %q\nwant %q", i, c.Action, c.Asked, c.Detail, got, want(c.Out))
		}
	}
	count(t, "vm", len(g.VM), 48)
	for i, c := range g.VM {
		if got := VMActionRefusal(c.Action, c.Host, c.Tools, c.IsNode); got != want(c.Out) {
			t.Fatalf("vm #%d %v:\n got %q\nwant %q", i, c, got, want(c.Out))
		}
	}
	count(t, "correction", len(g.Correction), 396)
	for i, c := range g.Correction {
		if got := ControlPlaneCorrection(c.Refused, c.RCA); got != want(c.Out) {
			t.Fatalf("correction #%d %q / %q:\n got %q\nwant %q", i, c.Refused, c.RCA, got, want(c.Out))
		}
	}
}
