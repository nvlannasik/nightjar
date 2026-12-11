package blocks

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// testdata/golden_tables.json is what the TS rca-tables and tour-tables produced for the same
// inputs (a scratch generator over the real modules, never committed). Never edited by hand.
type tableGolden struct {
	Spans []struct {
		In  string
		Out json.RawMessage
	}
	Evidence []struct {
		In    string
		Rows  [][2]string
		Table json.RawMessage
	}
	Actions []struct {
		In    string
		Rows  [][2]string
		Table json.RawMessage
	}
	Tour []struct {
		Name string
		In   *string
		Out  json.RawMessage
	}
	Strip []struct {
		Reply string
		Inv   *string
		Extra []string
		Out   string
	}
	Flows []struct {
		Name  string
		Model ClusterModel
		Ns    string
		Out   json.RawMessage
	}
}

func loadTables(t *testing.T) tableGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden_tables.json")
	if err != nil {
		t.Fatal(err)
	}
	var g tableGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func eq(t *testing.T, what string, got any, want json.RawMessage) {
	t.Helper()
	g, err := JSON(got)
	if err != nil {
		t.Fatal(err)
	}
	if g != string(want) {
		t.Errorf("%s differs from TS\n got  %.400s\n want %.400s", what, g, want)
	}
}

func TestToSpansEqualsTS(t *testing.T) {
	g := loadTables(t)
	wantCases(t, "spans", len(g.Spans), 28)
	for _, c := range g.Spans {
		eq(t, "ToSpans("+c.In+")", ToSpans(c.In), c.Out)
	}
}

func tableOrNull(b Block, ok bool) any {
	if !ok {
		return nil
	}
	return b
}

func TestEvidenceEqualsTS(t *testing.T) {
	g := loadTables(t)
	wantCases(t, "evidence", len(g.Evidence), 22)
	for _, c := range g.Evidence {
		if got := EvidenceRows(c.In); !rowsEq(got, c.Rows) {
			t.Errorf("EvidenceRows(%.60q) = %q, want %q", c.In, got, c.Rows)
		}
		b, ok := EvidenceTable(c.In)
		eq(t, "EvidenceTable("+c.In[:min(len(c.In), 60)]+")", tableOrNull(b, ok), c.Table)
	}
}

func TestActionsEqualsTS(t *testing.T) {
	g := loadTables(t)
	wantCases(t, "actions", len(g.Actions), 15)
	for _, c := range g.Actions {
		if got := ActionRows(c.In); !rowsEq(got, c.Rows) {
			t.Errorf("ActionRows(%.60q) = %q, want %q", c.In, got, c.Rows)
		}
		b, ok := ActionsTable(c.In)
		eq(t, "ActionsTable("+c.In[:min(len(c.In), 60)]+")", tableOrNull(b, ok), c.Table)
	}
}

func rowsEq(a, b [][2]string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestTourEqualsTS(t *testing.T) {
	g := loadTables(t)
	wantCases(t, "tour", len(g.Tour), 13)
	for _, c := range g.Tour {
		in := ""
		if c.In != nil {
			in = *c.In
		}
		tour, ok := TourBlocks(in)
		var got any
		if ok {
			got = tour
		}
		eq(t, "TourBlocks "+c.Name, got, c.Out)
	}
}

func TestStripRepeatedInventoryEqualsTS(t *testing.T) {
	g := loadTables(t)
	wantCases(t, "strip", len(g.Strip), 12)
	for i, c := range g.Strip {
		inv := ""
		if c.Inv != nil {
			inv = *c.Inv
		}
		if got := StripRepeatedInventory(c.Reply, inv, c.Extra...); got != c.Out {
			t.Errorf("strip #%d\n got  %q\n want %q", i, got, c.Out)
		}
	}
}

func TestFlowMessagesEqualsTS(t *testing.T) {
	g := loadTables(t)
	wantCases(t, "flows", len(g.Flows), 6)
	for _, c := range g.Flows {
		eq(t, "FlowMessages "+c.Name, FlowMessages(c.Model, c.Ns), c.Out)
	}
}

// A blank cell never reaches Slack: it is filled with a dash, and the Fake refuses one exactly as
// Slack does, so a regression fails here and not in a channel.
func TestNoTableCellIsEverEmpty(t *testing.T) {
	g := loadTables(t)
	f := &slackx.Fake{}
	post := func(bs ...Block) {
		t.Helper()
		if _, err := f.Post(t.Context(), slackx.Message{Channel: "C", Blocks: bs}); err != nil {
			t.Errorf("Slack would refuse: %v", err)
		}
	}
	for _, c := range g.Evidence {
		if b, ok := EvidenceTable(c.In); ok {
			post(b)
		}
	}
	for _, c := range g.Actions {
		if b, ok := ActionsTable(c.In); ok {
			post(b)
		}
	}
	for _, c := range g.Tour {
		in := ""
		if c.In != nil {
			in = *c.In
		}
		if tour, ok := TourBlocks(in); ok {
			post(tour.Blocks...)
		}
	}
	for _, c := range g.Flows {
		for _, m := range FlowMessages(c.Model, c.Ns) {
			post(m.Blocks...)
		}
	}
	if len(f.Calls()) < 20 {
		t.Fatalf("only %d tables exercised", len(f.Calls()))
	}
}

func TestBlankCellsAreFilled(t *testing.T) {
	b, ok := EvidenceTable("• — _k8s_events_\n• x — _k8s_events_")
	if !ok {
		t.Fatal("table refused")
	}
	if j, _ := JSON(b); !strings.Contains(j, `"text":"—"`) {
		t.Errorf("blank finding not filled: %s", j)
	}
	if hasEmptyCell([][2]string{{"a", "b"}}) {
		t.Error("a full row reported blank")
	}
}

// TS postRca's retry drops every table block and keeps the headings and the rest.
func TestWithoutTablesDropsOnlyTables(t *testing.T) {
	answer := "*🔴 Severity:* `High`\n\n*🔧 Recommended Actions*\n1. *Immediate:* a\n2. *Long-term:* b\n\n*📊 Evidence*\n• x — _k8s_a_\n• y — _k8s_b_\n\n*📈 Confidence:* `High`"
	card := RcaCard(answer, "", "")
	plain, dropped := WithoutTables(card)
	if !dropped || len(plain) != len(card)-2 {
		t.Fatalf("dropped=%v, %d -> %d blocks", dropped, len(card), len(plain))
	}
	for _, b := range plain {
		if b.Type() == "table" {
			t.Error("a table survived")
		}
	}
	if again, d := WithoutTables(plain); d || len(again) != len(plain) {
		t.Error("a card with no table reported a drop")
	}
	if !HasTables(card) || HasTables(plain) {
		t.Error("HasTables disagrees with WithoutTables")
	}
}

func TestRcaCardTablesOnlyWhenListLike(t *testing.T) {
	prose := "*📍 Root Cause*\nx\n\n*📊 Evidence*\njust a paragraph"
	if HasTables(RcaCard(prose, "", "")) {
		t.Error("a prose Evidence section became a table")
	}
}
