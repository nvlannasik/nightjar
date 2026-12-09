package guards

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// testdata/golden2.json is what the TS RCA-shape, confidence, echo, note, scope and intent guards
// answered for the same inputs (a scratch tsx script, never committed): a seeded corpus of RCA-ish
// fragments (severity and confidence lines in every drift, log-gap sentences, template slots,
// fabricated notes, intent words, JS line terminators, astral runes, Kelvin sign, long-window
// edges) plus mutations. A [text|null, flag] pair is null when the text is the input unchanged.
// NJ_GOLDEN2 points at a bigger scratch file for a one-off fuzz.
type pair [2]json.RawMessage

type golden2 struct {
	Cases []struct {
		S      string
		Gaps   []string
		Conf   string
		Gap    bool
		Cap    pair
		Unbnd  pair `json:"unbound"`
		Echo   pair
		Fab    pair
		Inv    bool
		Tour   bool
		Budget struct {
			MaxToolRounds *int
		}
	}
	Hist []struct {
		Blocks  []json.RawMessage
		Out     []json.RawMessage
		Dropped int
		Same    bool
	}
	ScopeCases []struct {
		First, Later []json.RawMessage
		Scope        []string
		Out          []string
	}
	Notices []struct {
		Missing []string
		Notice  string
	}
}

func loadGolden2(t *testing.T) golden2 {
	t.Helper()
	path := os.Getenv("NJ_GOLDEN2")
	if path == "" {
		path = "testdata/golden2.json"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var g golden2
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// want resolves a pair against the input: the text (input when null) and the flag as an int.
func (p pair) want(in string) (string, int) {
	text := in
	if string(p[0]) != "null" {
		_ = json.Unmarshal(p[0], &text)
	}
	var n int
	if string(p[1]) == "true" {
		n = 1
	} else if string(p[1]) != "false" {
		_ = json.Unmarshal(p[1], &n)
	}
	return text, n
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestGoldenTextGuards(t *testing.T) {
	g := loadGolden2(t)
	if len(g.Cases) < 500 {
		t.Fatalf("golden too thin: %d", len(g.Cases))
	}
	bad := 0
	fail := func(name, in string, got, want any) {
		if bad++; bad <= 25 {
			t.Errorf("%s(%q):\n got %#v\nwant %#v", name, short(in), got, want)
		}
	}
	for _, c := range g.Cases {
		if got := RcaGaps(c.S); !reflect.DeepEqual(got, c.Gaps) {
			fail("RcaGaps", c.S, got, c.Gaps)
		}
		if got := ParseConfidence(c.S); got != c.Conf {
			fail("ParseConfidence", c.S, got, c.Conf)
		}
		if got := AdmitsLogGap(c.S); got != c.Gap {
			fail("AdmitsLogGap", c.S, got, c.Gap)
		}
		check := func(name string, p pair, text string, n int) {
			wt, wn := p.want(c.S)
			if text != wt || n != wn {
				fail(name, c.S, []any{text, n}, []any{wt, wn})
			}
		}
		text, capped := CapConfidence(c.S, false)
		check("CapConfidence", c.Cap, text, b2i(capped))
		text, capped = CapForUnboundCluster(c.S)
		check("CapForUnboundCluster", c.Unbnd, text, b2i(capped))
		text, n := StripTemplateEcho(c.S)
		check("StripTemplateEcho", c.Echo, text, n)
		text, n = StripFabricatedNote(c.S)
		check("StripFabricatedNote", c.Fab, text, n)
		if WantsInvestigation(c.S) != c.Inv || WantsTour(c.S) != c.Tour {
			fail("intent", c.S, []bool{WantsInvestigation(c.S), WantsTour(c.S)}, []bool{c.Inv, c.Tour})
		}
		rounds, ok := MentionBudget(c.S, Rounds{Mention: 2, Tour: 4})
		if (c.Budget.MaxToolRounds != nil) != ok || ok && rounds != *c.Budget.MaxToolRounds {
			fail("MentionBudget", c.S, []any{rounds, ok}, c.Budget.MaxToolRounds)
		}
	}
	t.Logf("%d cases", len(g.Cases))
}

// jsBlocks decodes TS blocks; `namespace: null` and a missing input are the same to the guards.
func jsBlocks(t *testing.T, raw []json.RawMessage) []wire.ContentBlock {
	t.Helper()
	out := make([]wire.ContentBlock, len(raw))
	for i, r := range raw {
		if err := json.Unmarshal(r, &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestGoldenHistoryContent(t *testing.T) {
	for i, c := range loadGolden2(t).Hist {
		in := jsBlocks(t, c.Blocks)
		got, dropped := HistoryContent(in)
		if dropped != c.Dropped || !reflect.DeepEqual(got, jsBlocks(t, c.Out)) || (len(in) > 0 && c.Same != (&got[0] == &in[0])) {
			t.Errorf("case %d: dropped %d want %d, same=%v want %v", i, dropped, c.Dropped, len(in) > 0 && &got[0] == &in[0], c.Same)
		}
	}
}

func TestGoldenScope(t *testing.T) {
	for i, c := range loadGolden2(t).ScopeCases {
		scope := NamespacesOf(jsBlocks(t, c.First))
		if got := keys(scope); !reflect.DeepEqual(got, sortedCopy(c.Scope)) {
			t.Errorf("case %d scope %v want %v", i, got, c.Scope)
		}
		ids := []string{}
		for _, b := range OutOfScope(jsBlocks(t, c.Later), scope) {
			ids = append(ids, b.ID)
		}
		if !reflect.DeepEqual(ids, c.Out) && !(len(ids) == 0 && len(c.Out) == 0) {
			t.Errorf("case %d out %v want %v", i, ids, c.Out)
		}
	}
}

func sortedCopy(s []string) []string {
	out := append([]string{}, s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestGoldenGapNotices(t *testing.T) {
	g := loadGolden2(t)
	if len(g.Notices) < 8 {
		t.Fatal("thin")
	}
	for _, n := range g.Notices {
		if got := RcaGapNotice(n.Missing); got != n.Notice {
			t.Errorf("%v:\n got %q\nwant %q", n.Missing, got, n.Notice)
		}
	}
}
