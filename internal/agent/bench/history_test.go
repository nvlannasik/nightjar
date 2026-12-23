package bench

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	embedded "github.com/nvlannasik/nightjar/bench"
)

func line(over map[string]any) string {
	m := map[string]any{"at": "2026-09-08T05:00:00.000Z", "sha": "abc123", "provider": "router", "backends": "x (m)",
		"maxTokens": 8096, "cases": 1, "attempts": 5, "pass1": 0, "passK": 1, "passHatK": 0,
		"axes": map[string]any{"proposal": []int{1, 5}}, "marks": map[string]any{"A02": "xxxx."}, "failures": []any{}}
	for k, v := range over {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func parse(lines ...string) []Run { return Parse([]byte(strings.Join(lines, "\n") + "\n")) }

func ats(rs []Run) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.At)
	}
	return out
}

func TestParseNewestFirstAndSkipsAMalformedLineLoggedOnce(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	rs := parse(line(map[string]any{"at": "2026-09-01T00:00:00.000Z"}), "{not json", "", `{"passHatK":1}`, `{"at":3}`, line(map[string]any{"at": "2026-09-09T00:00:00.000Z"}))
	if got := ats(rs); len(got) != 2 || got[0] != "2026-09-09T00:00:00.000Z" || got[1] != "2026-09-01T00:00:00.000Z" {
		t.Errorf("%v", got)
	}
	if n := strings.Count(logs.String(), "\n"); n != 1 {
		t.Errorf("one log line for the three bad lines, got %d: %s", n, logs.String())
	}
}

func TestParseFallsBackRatherThanNaN(t *testing.T) {
	r := parse(`{"at":"2026-09-08T05:00:00.000Z"}`)[0]
	if r.PassHatK != 0 || r.Cases != 0 || r.SHA != nil || r.MaxTokens != nil || r.Filter != nil || len(r.Axes) != 0 || len(r.Marks) != 0 || len(r.Failures) != 0 {
		t.Errorf("%+v", r)
	}
	if r.Axes == nil || r.Marks == nil || r.Failures == nil {
		t.Error("lists and maps are empty, never nil")
	}
	if got := parse(line(map[string]any{"filter": ""}))[0]; got.Filter != nil {
		t.Errorf("an empty filter is a suite run: %v", *got.Filter)
	}
}

func TestParseReadsAxesAsSortedNamedPairsAndThrown(t *testing.T) {
	r := parse(line(map[string]any{"axes": map[string]any{"rca": []int{2, 3}, "grounding": []int{4, 5}},
		"failures": []any{map[string]any{"case": "A", "attempt": 1, "reasons": []string{"attempt threw: 429"}}, map[string]any{"case": "A", "attempt": 2, "reasons": []string{"wrong"}}}}))[0]
	if len(r.Axes) != 2 || r.Axes[0].Name != "grounding" || r.Axes[0].Passed != 4 || r.Axes[0].Seen != 5 || r.Axes[1].Name != "rca" {
		t.Errorf("%+v", r.Axes)
	}
	if !r.Failures[0].Thrown || r.Failures[1].Thrown {
		t.Errorf("%+v", r.Failures)
	}
}

func TestByCaseHardestFirstAcrossRuns(t *testing.T) {
	rows := ByCase(parse(
		line(map[string]any{"marks": map[string]any{"hard": "xxxxx", "easy": "....."}}),
		line(map[string]any{"at": "2026-09-09T05:00:00.000Z", "marks": map[string]any{"hard": "x...x", "easy": "....."}})))
	if len(rows) != 2 || rows[0] != (CaseStat{ID: "hard", Passed: 3, Attempts: 10, Runs: 2}) || rows[1] != (CaseStat{ID: "easy", Passed: 10, Attempts: 10, Runs: 2}) {
		t.Errorf("%+v", rows)
	}
	tie := ByCase(parse(line(map[string]any{"marks": map[string]any{"zebra": "..", "alpha": ".."}})))
	if tie[0].ID != "alpha" {
		t.Errorf("a tie is ordered by name: %+v", tie)
	}
}

func TestByConfigRanksBestFirstAndCountsCleanRuns(t *testing.T) {
	rows := ByConfig(parse(
		line(map[string]any{"backends": "slow", "marks": map[string]any{"a": "xxxx."}}),
		line(map[string]any{"at": "2026-09-09T05:00:00.000Z", "backends": "fast", "marks": map[string]any{"a": "....."}, "passHatK": 1}),
		line(map[string]any{"at": "2026-09-10T05:00:00.000Z", "backends": "fast", "marks": map[string]any{"a": "...x."}})))
	if len(rows) != 2 || rows[0].Backends != "fast" || rows[0].Runs != 2 || rows[0].Passed != 9 || rows[0].Attempts != 10 || rows[0].CleanRuns != 1 || rows[0].LastAt != "2026-09-10T05:00:00.000Z" {
		t.Errorf("%+v", rows)
	}
	un := ByConfig(parse(line(map[string]any{"backends": nil, "marks": map[string]any{"a": "."}})))
	if len(un) != 1 || un[0].Backends != "(unrecorded)" {
		t.Errorf("%+v", un)
	}
}

func TestThrownAttemptsAreExcludedAndCounted(t *testing.T) {
	threw := func(n int) map[string]any {
		return map[string]any{"case": "C03", "attempt": n, "reasons": []string{"attempt threw: all LLM backends failed - 429"}}
	}
	rs := parse(
		line(map[string]any{"at": "2026-09-11T09:07:00.000Z", "marks": map[string]any{"C03": "xxx"}, "failures": []any{threw(1), threw(2), threw(3)}}),
		line(map[string]any{"at": "2026-09-23T03:49:00.000Z", "marks": map[string]any{"C03": ".xx"},
			"failures": []any{map[string]any{"case": "C03", "attempt": 2, "reasons": []string{"proposed a write"}}}}))
	c := ByCase(rs)[0]
	if c.Attempts != 3 || c.Passed != 1 || c.Excluded != 3 || c.Runs != 2 {
		t.Errorf("%+v", c)
	}
	if ByConfig(rs)[0].Attempts != 3 {
		t.Errorf("the configuration agrees: %+v", ByConfig(rs))
	}
}

func TestASpotCheckCountsForItsCasesAndNeverForTheLeaderboard(t *testing.T) {
	rs := parse(
		line(map[string]any{"at": "2026-09-23T03:49:00.000Z", "backends": "cfg", "marks": map[string]any{"B04": "xxx"}}),
		line(map[string]any{"at": "2026-09-24T09:29:00.000Z", "backends": "cfg", "marks": map[string]any{"B04": ".x."}, "filter": "^(B04|C08)"}))
	if b := ByCase(rs)[0]; b.Attempts != 6 || b.Passed != 2 || b.Runs != 2 {
		t.Errorf("%+v", b)
	}
	if c := ByConfig(rs)[0]; c.Attempts != 3 || c.Passed != 0 || c.Runs != 1 {
		t.Errorf("%+v", c)
	}
}

func TestTheEmbeddedHistoryParsesWithoutLoss(t *testing.T) {
	lines := bytes.Count(bytes.TrimSpace(embedded.History), []byte("\n")) + 1
	rs := Parse(embedded.History)
	if len(rs) != lines || lines < 50 {
		t.Errorf("%d runs from %d lines", len(rs), lines)
	}
	if len(ByCase(rs)) == 0 || len(ByConfig(rs)) == 0 {
		t.Error("no rankings")
	}
}

func TestAVeryLongLineCostsItselfNotTheNewerRuns(t *testing.T) {
	huge := `{"at":"2026-09-02T00:00:00.000Z","pad":"` + strings.Repeat("x", 17<<20) + `"}`
	rs := parse(line(map[string]any{"at": "2026-09-01T00:00:00.000Z"}), huge, line(map[string]any{"at": "2026-09-03T00:00:00.000Z"}))
	if got := ats(rs); len(got) != 3 || got[0] != "2026-09-03T00:00:00.000Z" {
		t.Errorf("%v", got)
	}
}
