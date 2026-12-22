package hosts

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/vm"
)

// testdata/golden.json is what the TS code produced (dashboard/nodes.ts buildNodesModel, and the figures
// historyPanel draws from node-views.ts lowestAvailableBuckets and agent/vm/history.ts summarizeHistory) for
// the same invented inputs; made by a scratch tsx script and never edited by hand.
type goldenFile struct {
	Build []struct {
		Name  string
		Input goldenInput
		Want  json.RawMessage
	}
	Week []struct {
		Name   string
		Now    time.Time
		Points []vm.StoredPoint
		Lowest []struct {
			Label string
			Value int
		}
		Moved    []struct{ Name, Start, End, Change string }
		RootDisk map[string]any
		Gaps     []string
	}
	Sort struct{ Names, Sorted []string }
}

type goldenInput struct {
	Hosts    []vm.VMHostRow
	Actions  []vm.VMActionRow
	Clusters []struct {
		Name        string
		Nodes       []map[string]any
		NodePods    map[string]map[string]any
		Leases      map[string]string
		Unavailable []string
	}
	Local       string
	Unavailable []string
}

func (g goldenInput) input() Input {
	in := Input{Hosts: g.Hosts, Actions: g.Actions, Local: g.Local, Unavailable: g.Unavailable}
	for _, c := range g.Clusters {
		in.Clusters = append(in.Clusters, ClusterRead{Name: c.Name, Answered: c.Nodes != nil, Nodes: c.Nodes, NodePods: c.NodePods, Leases: c.Leases, Unavailable: c.Unavailable})
	}
	return in
}

func readGolden(t *testing.T) goldenFile {
	t.Helper()
	b, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldenFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

var isoTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z$`)

// canon decodes JSON into plain values, writing every UTC timestamp the way JS toISOString does: Go
// leaves off trailing zero milliseconds.
func canon(t *testing.T, b []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	var walk func(any) any
	walk = func(x any) any {
		switch y := x.(type) {
		case map[string]any:
			for k, e := range y {
				y[k] = walk(e)
			}
		case []any:
			for i, e := range y {
				y[i] = walk(e)
			}
		case string:
			if ts, err := time.Parse(time.RFC3339Nano, y); err == nil && isoTime.MatchString(y) {
				return ts.UTC().Format("2006-01-02T15:04:05.000Z")
			}
		}
		return x
	}
	return walk(v)
}

func TestBuildMatchesTS(t *testing.T) {
	g := readGolden(t)
	if len(g.Build) != 26 {
		t.Fatalf("golden has %d build cases, want 26: the set was changed or truncated", len(g.Build))
	}
	for _, c := range g.Build {
		got, err := json.Marshal(Build(c.Input.input()))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(canon(t, got), canon(t, c.Want)) {
			t.Errorf("%s:\n got %s\nwant %s", c.Name, got, c.Want)
		}
	}
}

func TestWeekMatchesTS(t *testing.T) {
	g := readGolden(t)
	if len(g.Week) != 9 {
		t.Fatalf("golden has %d week cases, want 9: the set was changed or truncated", len(g.Week))
	}
	for _, c := range g.Week {
		h := Week(c.Points, c.Now)
		if len(c.Points) == 0 {
			if len(h.Lowest) != 0 {
				t.Errorf("%s: no points, yet %d buckets", c.Name, len(h.Lowest))
			}
		} else if len(h.Lowest) != len(c.Lowest) {
			t.Fatalf("%s: %d buckets, want %d", c.Name, len(h.Lowest), len(c.Lowest))
		}
		for i, b := range h.Lowest {
			label := b.At.UTC().Format("01-02 15") + "h"
			silent := b.Mi == nil
			if label != c.Lowest[i].Label || (silent && c.Lowest[i].Value != 0) || (!silent && *b.Mi != c.Lowest[i].Value) {
				t.Errorf("%s: bucket %d is %s %v, want %+v", c.Name, i, label, b.Mi, c.Lowest[i])
			}
		}
		var moved []struct{ Name, Start, End, Change string }
		for _, m := range h.Moved {
			moved = append(moved, struct{ Name, Start, End, Change string }(m))
		}
		if !slices.Equal(moved, c.Moved) {
			t.Errorf("%s: moved %v, want %v", c.Name, moved, c.Moved)
		}
		if !slices.Equal(h.Gaps, c.Gaps) {
			t.Errorf("%s: gaps %v, want %v", c.Name, h.Gaps, c.Gaps)
		}
		sameDisk(t, c.Name, h.RootDisk, c.RootDisk)
	}
}

func sameDisk(t *testing.T, name string, got *RootDisk, want map[string]any) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Errorf("%s: root disk %+v, want %v", name, got, want)
		return
	}
	if got == nil {
		return
	}
	filling := want["daysToFull"] != nil
	switch {
	case got.UsedPercent != want["usedPercentNow"]:
		t.Errorf("%s: used %v, want %v", name, got.UsedPercent, want["usedPercentNow"])
	case filling && (got.Forecast != nil || *got.ChangePerDay != want["changePerDay"] || *got.DaysToFull != want["daysToFull"]):
		t.Errorf("%s: filling disk %+v, want %v", name, got, want)
	case !filling && (got.ChangePerDay != nil || got.DaysToFull != nil || *got.Forecast != want["forecast"]):
		t.Errorf("%s: forecast %+v, want %v", name, got, want)
	}
}

// The attention sort ends in JS localeCompare; the names are the ones a cluster is likely to hold plus the
// punctuation, case and accents that tell the collations apart.
func TestSortOrderMatchesLocaleCompare(t *testing.T) {
	g := readGolden(t)
	if len(g.Sort.Names) != 43 {
		t.Fatalf("golden has %d names, want 43", len(g.Sort.Names))
	}
	var cards []Card
	for _, n := range slices.Backward(g.Sort.Names) {
		cards = append(cards, Card{Name: n, Flags: []Flag{}})
	}
	sortCards(cards)
	var got []string
	for _, c := range cards {
		got = append(got, c.Name)
	}
	if !slices.Equal(got, g.Sort.Sorted) {
		t.Errorf("got %q\nwant %q", got, g.Sort.Sorted)
	}
}
