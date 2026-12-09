package loop

import (
	"encoding/json"
	"os"
	"testing"
)

// The goldens are TS output (scratch generator, never committed) on the same inputs. control_golden.json
// is the behaviour grid; tool_keys.json is every tool call of the six replay traces plus edge cases.
type controlGolden struct {
	Notices map[string]string `json:"notices"`
	Forced  []struct {
		ToolRounds, MaxToolRounds, Iterations, MaxIterations, Depth int
		OutOfTime                                                   bool
		Notice                                                      string
	} `json:"forced"`
	Placeholder []struct {
		Input map[string]any
		Hit   *string
	} `json:"placeholder"`
	Windows []struct {
		Input  map[string]any
		Window []float64
	} `json:"windows"`
	LogLines []struct {
		Content string
		Lines   bool
	} `json:"logLines"`
	Stamp []struct {
		Ms    int64
		Stamp string
	} `json:"stamp"`
	Stale []struct {
		Stamps []int64
		Now    int64
		Notice string
	} `json:"stale"`
	StalePlain struct {
		History []struct{ Role, Content string }
		Now     int64
		Notice  string
	} `json:"stalePlain"`
	Refusal []struct {
		Hit, Ns, Out string
	} `json:"refusal"`
	Declines []struct {
		Mode, Answer string
		Declines     bool
	} `json:"declines"`
	Fabricates []struct {
		Answer     string
		Fabricates bool
	} `json:"fabricates"`
	Fallback []struct {
		Rounds int
		Out    string
	} `json:"fallback"`
	TraceCount int `json:"traceCount"`
	KeyCount   int `json:"keyCount"`
}

func loadGolden(t *testing.T) controlGolden {
	t.Helper()
	b, err := os.ReadFile("testdata/control_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g controlGolden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}
