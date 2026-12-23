package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
)

func hist(over map[string]any) string {
	m := map[string]any{"at": "2026-09-08T05:00:00.000Z", "sha": "abc", "provider": "router", "backends": "cfg", "maxTokens": 8096,
		"cases": 2, "attempts": 3, "pass1": 0.5, "passK": 1, "passHatK": 0, "axes": map[string]any{"rca": []int{2, 3}, "grounding": []int{3, 3}},
		"marks": map[string]any{"A01": "x.."}, "failures": []any{map[string]any{"case": "A01", "attempt": 1, "reasons": []string{"attempt threw: 429"}}}}
	for k, v := range over {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func benchRig(t *testing.T, lines ...string) *rig {
	t.Helper()
	return newRig(t, func(d *Deps) { d.BenchHistory = []byte(strings.Join(lines, "\n") + "\n") })
}

func TestBenchHistoryAnswersTheContract(t *testing.T) {
	r := benchRig(t, hist(nil), "{broken", hist(map[string]any{"at": "2026-09-09T00:00:00.000Z", "backends": nil, "filter": "^A01", "marks": map[string]any{"A01": "..."}, "failures": []any{}}))
	code, body := r.getDev("/bench/history")
	h := sameJSON[gen.BenchHistory](t, body)
	if code != 200 || len(h.Runs) != 2 || h.Runs[0].At != "2026-09-09T00:00:00.000Z" {
		t.Fatalf("%d %s", code, body)
	}
	run := h.Runs[1]
	if run.Sha == nil || *run.Sha != "abc" || run.MaxTokens == nil || *run.MaxTokens != 8096 || run.Pass1 != 0.5 || run.Filter != nil ||
		len(run.Axes) != 2 || run.Axes[0].Name != "grounding" || run.Marks["A01"] != "x.." || len(run.Failures) != 1 || !run.Failures[0].Thrown {
		t.Errorf("%+v", run)
	}
	if h.Runs[0].Filter == nil || *h.Runs[0].Filter != "^A01" || h.Runs[0].Backends != nil {
		t.Errorf("the spot check says so: %+v", h.Runs[0])
	}
	// the thrown attempt is excluded; the spot check counts for the case but not for the configuration
	if len(h.ByCase) != 1 || h.ByCase[0] != (gen.BenchCase{Id: "A01", Passed: 5, Attempts: 5, Runs: 2, Excluded: 1}) {
		t.Errorf("by_case %+v", h.ByCase)
	}
	if len(h.ByConfig) != 1 || h.ByConfig[0].Backends != "cfg" || h.ByConfig[0].Runs != 1 || h.ByConfig[0].Attempts != 2 {
		t.Errorf("by_config %+v", h.ByConfig)
	}
}

func TestBenchHistoryIsTheNewestTwentyAndTheRankingsReadTheSameTwenty(t *testing.T) {
	var lines []string
	lines = append(lines, hist(map[string]any{"at": "2026-01-01T00:00:00.000Z", "backends": "old-only", "marks": map[string]any{"OLD": "."}, "failures": []any{}}))
	for i := range 20 {
		lines = append(lines, hist(map[string]any{"at": fmt.Sprintf("2026-02-%02dT00:00:00.000Z", i+1), "failures": []any{}}))
	}
	_, body := benchRig(t, lines...).getDev("/bench/history")
	h := sameJSON[gen.BenchHistory](t, body)
	if len(h.Runs) != 20 || h.Runs[19].At != "2026-02-01T00:00:00.000Z" {
		t.Errorf("%d runs, oldest shown %s", len(h.Runs), h.Runs[len(h.Runs)-1].At)
	}
	for _, c := range h.ByCase {
		if c.Id == "OLD" {
			t.Error("a run outside the twenty is in by_case")
		}
	}
	for _, c := range h.ByConfig {
		if c.Backends == "old-only" {
			t.Error("a run outside the twenty is in by_config")
		}
	}
}

func TestBenchHistoryEmptyIsListsNotNull(t *testing.T) {
	code, body := benchRig(t, "{broken").getDev("/bench/history")
	if code != 200 || !strings.Contains(body, `"runs":[]`) || !strings.Contains(body, `"by_case":[]`) || !strings.Contains(body, `"by_config":[]`) {
		t.Errorf("%d %s", code, body)
	}
	if code, _ := benchRig(t, hist(nil)).getAs("read_only", "/bench/history"); code != 403 {
		t.Errorf("%d", code)
	}
}
