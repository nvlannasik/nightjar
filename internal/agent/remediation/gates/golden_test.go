package gates

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/golden.json is what the TS gates answered for the same inputs (a scratch tsx generator,
// never committed). Every section asserts its exact case count and compares the raw string.
type golden struct {
	Kind []struct {
		Action string
		Params map[string]any
		CI     int
		Out    *string
	}
	Holds []struct {
		Listing, Name string
		Out           *bool
	}
	Canon []struct{ In, Out string }
	Image []struct {
		Action  string
		Params  map[string]any
		Listing string
		Out     *string
	}
	RowsProbe []struct {
		Rec    string
		Params map[string]any
		Out    *string
	}
	Resources []struct {
		Action string
		Params map[string]any
		Rec    string
		Out    *string
	}
	OOM []struct {
		Action   string
		Params   map[string]any
		Rec      string
		Observed *string
		Out      *string
	}
	Recs map[string]string
}

var (
	gold      golden
	goldCombo []map[string]string
)

func TestMain(m *testing.M) {
	b, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		panic(err)
	}
	var raw struct {
		Combos []map[string]string
	}
	if err := json.Unmarshal(b, &gold); err != nil {
		panic(err)
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		panic(err)
	}
	goldCombo = raw.Combos
	os.Exit(m.Run())
}

func want(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func count(t *testing.T, name string, got, exact int) {
	t.Helper()
	if got != exact {
		t.Fatalf("%s: %d golden cases, want exactly %d", name, got, exact)
	}
}

func TestGoldenKind(t *testing.T) {
	count(t, "kind", len(gold.Kind), 3106)
	count(t, "combos", len(goldCombo), 186)
	for i, c := range gold.Kind {
		if got := WrongKindRefusal(c.Action, c.Params, goldCombo[c.CI]); got != want(c.Out) {
			t.Fatalf("kind #%d %v %v:\n got %q\nwant %q", i, c.Action, c.Params, got, want(c.Out))
		}
	}
	count(t, "holds", len(gold.Holds), 47)
	for i, c := range gold.Holds {
		holds, known := HoldsWorkload(c.Listing, c.Name)
		if known != (c.Out != nil) || (known && holds != *c.Out) {
			t.Fatalf("holds #%d %q %q: got (%v,%v) want %v", i, c.Listing, c.Name, holds, known, c.Out)
		}
	}
}

func TestGoldenImage(t *testing.T) {
	count(t, "canon", len(gold.Canon), 41)
	for _, c := range gold.Canon {
		if got := CanonicalImage(c.In); got != c.Out {
			t.Fatalf("canonical %q: got %q want %q", c.In, got, c.Out)
		}
	}
	count(t, "image", len(gold.Image), 1064)
	for i, c := range gold.Image {
		if got := NoOpImageRefusal(c.Action, c.Params, c.Listing); got != want(c.Out) {
			t.Fatalf("image #%d %v %q:\n got %q\nwant %q", i, c.Params, c.Listing, got, want(c.Out))
		}
	}
}

func TestGoldenResources(t *testing.T) {
	count(t, "recs", len(gold.Recs), 25)
	count(t, "rowsProbe", len(gold.RowsProbe), 100)
	for i, c := range gold.RowsProbe {
		if got := NoOpResourcesRefusal("k8s_set_resources", c.Params, gold.Recs[c.Rec]); got != want(c.Out) {
			t.Fatalf("rows #%d %s %v:\n got %q\nwant %q", i, c.Rec, c.Params, got, want(c.Out))
		}
	}
	count(t, "resources", len(gold.Resources), 2213)
	for i, c := range gold.Resources {
		if got := NoOpResourcesRefusal(c.Action, c.Params, gold.Recs[c.Rec]); got != want(c.Out) {
			t.Fatalf("resources #%d %s %v:\n got %q\nwant %q", i, c.Rec, c.Params, got, want(c.Out))
		}
	}
}

func TestGoldenOOM(t *testing.T) {
	count(t, "oom", len(gold.OOM), 5033)
	for i, c := range gold.OOM {
		if got := OOMShrinkRefusal(c.Action, c.Params, gold.Recs[c.Rec], want(c.Observed)); got != want(c.Out) {
			t.Fatalf("oom #%d %s %v observed=%v:\n got %q\nwant %q", i, c.Rec, c.Params, c.Observed, got, want(c.Out))
		}
	}
}
