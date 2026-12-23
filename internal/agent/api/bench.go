package api

import (
	"context"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/bench"
)

// benchRunsShown is how many runs the page shows, and how many the two rankings read (as the TS page did).
const benchRunsShown = 20

// GetBenchHistory answers the newest runs of the committed history and what the same runs say by case and by
// configuration. The history is the file embedded in this binary, so it is as of the image.
func (h *handlers) GetBenchHistory(context.Context, gen.GetBenchHistoryRequestObject) (gen.GetBenchHistoryResponseObject, error) {
	runs := h.benchRuns()
	if len(runs) > benchRunsShown {
		runs = runs[:benchRunsShown]
	}
	out := gen.BenchHistory{Runs: make([]gen.BenchRun, 0, len(runs)), ByCase: []gen.BenchCase{}, ByConfig: []gen.BenchConfig{}}
	for _, r := range runs {
		out.Runs = append(out.Runs, benchRun(r))
	}
	for _, c := range bench.ByCase(runs) {
		out.ByCase = append(out.ByCase, gen.BenchCase{Id: c.ID, Passed: c.Passed, Attempts: c.Attempts, Runs: c.Runs, Excluded: c.Excluded})
	}
	for _, c := range bench.ByConfig(runs) {
		out.ByConfig = append(out.ByConfig, gen.BenchConfig{Backends: c.Backends, Provider: c.Provider, Runs: c.Runs, Passed: c.Passed,
			Attempts: c.Attempts, CleanRuns: c.CleanRuns, LastAt: c.LastAt})
	}
	return gen.GetBenchHistory200JSONResponse(out), nil
}

func benchRun(r bench.Run) gen.BenchRun {
	out := gen.BenchRun{At: r.At, Sha: r.SHA, Provider: r.Provider, Backends: r.Backends, MaxTokens: r.MaxTokens, Cases: r.Cases, Attempts: r.Attempts,
		Pass1: r.Pass1, PassK: r.PassK, PassHatK: r.PassHatK, Marks: r.Marks, Filter: r.Filter,
		Axes: make([]gen.BenchAxis, 0, len(r.Axes)), Failures: make([]gen.BenchFailure, 0, len(r.Failures))}
	for _, a := range r.Axes {
		out.Axes = append(out.Axes, gen.BenchAxis{Name: a.Name, Passed: a.Passed, Seen: a.Seen})
	}
	for _, f := range r.Failures {
		out.Failures = append(out.Failures, gen.BenchFailure{Case: f.Case, Attempt: f.Attempt, Reasons: f.Reasons, Thrown: f.Thrown})
	}
	return out
}
