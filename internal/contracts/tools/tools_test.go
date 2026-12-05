package tools_test

import (
	"os"
	"testing"

	"github.com/nvlannasik/nightjar/internal/contracts/internal/goldentest"
	"github.com/nvlannasik/nightjar/internal/contracts/tools"
)

func TestGoldenRoundTrip(t *testing.T) {
	goldentest.Run(t, map[string]func() any{
		"loki_empty_": func() any { return &tools.LokiEmpty{} },
		"rightsizing": func() any { return &tools.Rightsizing{} },
	})
}

func TestFindByNameHintMatchesTheServer(t *testing.T) {
	golden, err := os.ReadFile("testdata/find_by_name_hint.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(golden) != tools.FindByNameHint {
		t.Fatalf("hint drifted:\n golden: %q\n    got: %q", golden, tools.FindByNameHint)
	}
}

func TestLokiEmptyKeepsItsMarkers(t *testing.T) {
	b, err := responseMarshal(tools.NewLokiEmpty(tools.VerdictNoMatch, 2, "n"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"streams":[],"noLogLines":true,"namespacesWithLogs":2,"verdict":"no_match","note":"n"}`
	if string(b) != want {
		t.Fatalf("got %s", b)
	}
}

func TestOOMFlagIsInTheGolden(t *testing.T) {
	b, err := os.ReadFile("testdata/rightsizing.json")
	if err != nil || !contains(string(b), `"`+tools.FlagOOMKilled+`"`) {
		t.Fatalf("the rightsizing golden must carry the %s flag: %v", tools.FlagOOMKilled, err)
	}
}
