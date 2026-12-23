// Package bench reads the benchmark's committed history and does its arithmetic: the runs, the pass rate per
// case and per configuration. The file is nightjar/bench/results/history.jsonl, one run per line.
package bench

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"sort"
	"strings"
)

// Axis is one scored axis of a run: passed of seen.
type Axis struct {
	Name         string
	Passed, Seen int
}

// Failure is one attempt that did not pass. Thrown means it died before the model answered.
type Failure struct {
	Case    string
	Attempt int
	Reasons []string
	Thrown  bool
}

// Run is one line of the history.
type Run struct {
	At                      string
	SHA, Provider, Backends *string
	MaxTokens               *int
	Cases, Attempts         int
	Pass1, PassK, PassHatK  float64
	Axes                    []Axis
	Marks                   map[string]string // case id -> one character per attempt: "." pass, "x" fail
	Failures                []Failure
	Filter                  *string // the --filter of a spot check; nil for a whole-suite run
}

// CaseStat is the pass rate of one case over every attempt that reached the model.
type CaseStat struct {
	ID                               string
	Passed, Attempts, Runs, Excluded int
}

// ConfigStat is the same numbers grouped by what was measured.
type ConfigStat struct {
	Backends                          string
	Provider                          *string
	Runs, Passed, Attempts, CleanRuns int
	LastAt                            string
}

const threw = "attempt threw:"

type rawRun struct {
	At        *string           `json:"at"`
	SHA       *string           `json:"sha"`
	Provider  *string           `json:"provider"`
	Backends  *string           `json:"backends"`
	MaxTokens *int              `json:"maxTokens"`
	Cases     int               `json:"cases"`
	Attempts  int               `json:"attempts"`
	Pass1     float64           `json:"pass1"`
	PassK     float64           `json:"passK"`
	PassHatK  float64           `json:"passHatK"`
	Axes      map[string][2]int `json:"axes"`
	Marks     map[string]string `json:"marks"`
	Failures  []struct {
		Case    string   `json:"case"`
		Attempt int      `json:"attempt"`
		Reasons []string `json:"reasons"`
	} `json:"failures"`
	Filter *string `json:"filter"`
}

func nonEmpty(s *string) *string {
	if s == nil || *s == "" {
		return nil
	}
	return s
}

// Parse is the history newest first (the file is appended to, so its last line is the newest). A line that is
// not a run is skipped, and the skips are logged as one line: one interrupted write must not take out the rest.
func Parse(raw []byte) []Run {
	var out []Run
	skipped := 0
	for _, ln := range bytes.Split(raw, []byte("\n")) { // not a Scanner: one very long line must cost only itself
		if len(bytes.TrimSpace(ln)) == 0 {
			continue
		}
		var r rawRun
		if err := json.Unmarshal(ln, &r); err != nil || r.At == nil {
			skipped++
			continue
		}
		out = append(out, toRun(r))
	}
	if skipped > 0 {
		slog.Warn("bench: skipped lines of the history that are not runs", "lines", skipped)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func toRun(r rawRun) Run {
	run := Run{At: *r.At, SHA: nonEmpty(r.SHA), Provider: nonEmpty(r.Provider), Backends: nonEmpty(r.Backends), MaxTokens: r.MaxTokens,
		Cases: r.Cases, Attempts: r.Attempts, Pass1: r.Pass1, PassK: r.PassK, PassHatK: r.PassHatK, Marks: r.Marks,
		Axes: []Axis{}, Failures: []Failure{}, Filter: nonEmpty(r.Filter)}
	if run.Marks == nil {
		run.Marks = map[string]string{}
	}
	for name, p := range r.Axes {
		run.Axes = append(run.Axes, Axis{name, p[0], p[1]})
	}
	sort.Slice(run.Axes, func(i, j int) bool { return run.Axes[i].Name < run.Axes[j].Name })
	for _, f := range r.Failures {
		x := Failure{Case: f.Case, Attempt: f.Attempt, Reasons: f.Reasons}
		if x.Reasons == nil {
			x.Reasons = []string{}
		}
		for _, why := range f.Reasons {
			x.Thrown = x.Thrown || strings.HasPrefix(why, threw)
		}
		run.Failures = append(run.Failures, x)
	}
	return run
}

type attempt struct {
	id string
	n  int
}

// thrown is the attempts of a run that died before the model answered: a 429 or a timeout measures the
// backend, not the agent, and a rate that is kept for ever must not hold it against a case.
func (r Run) thrown() map[attempt]bool {
	out := map[attempt]bool{}
	for _, f := range r.Failures {
		if f.Thrown {
			out[attempt{f.Case, f.Attempt}] = true
		}
	}
	return out
}

// counted walks a run's marks, calling add for each attempt that reached the model and skip for the others;
// the mark's position is its attempt number.
func (r Run) counted(id string, add func(passed bool), skip func()) {
	thrown := r.thrown()
	for i, m := range []rune(r.Marks[id]) {
		if thrown[attempt{id, i + 1}] {
			skip()
			continue
		}
		add(m != 'x')
	}
}

// ByCase is the pass rate per case over every run given (spot checks included), hardest first, a tie by name.
func ByCase(runs []Run) []CaseStat {
	acc := map[string]*CaseStat{}
	for _, r := range runs {
		for id := range r.Marks {
			c := acc[id]
			if c == nil {
				c = &CaseStat{ID: id}
				acc[id] = c
			}
			c.Runs++
			r.counted(id, func(ok bool) {
				c.Attempts++
				if ok {
					c.Passed++
				}
			}, func() { c.Excluded++ })
		}
	}
	out := make([]CaseStat, 0, len(acc))
	for _, c := range acc {
		out = append(out, *c)
	}
	rate := func(c CaseStat) float64 {
		if c.Attempts == 0 {
			return 0
		}
		return float64(c.Passed) / float64(c.Attempts)
	}
	sort.Slice(out, func(i, j int) bool {
		if ri, rj := rate(out[i]), rate(out[j]); ri != rj {
			return ri < rj
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ByConfig is the same grouped by backends, whole-suite runs only (a subset's rate answers another question),
// best first. runs is newest first.
func ByConfig(runs []Run) []ConfigStat {
	var order []string
	acc := map[string]*ConfigStat{}
	for _, r := range runs {
		if r.Filter != nil {
			continue
		}
		key := "(unrecorded)"
		if r.Backends != nil {
			key = *r.Backends
		}
		c := acc[key]
		if c == nil {
			c = &ConfigStat{Backends: key, Provider: r.Provider, LastAt: r.At}
			acc[key] = c
			order = append(order, key)
		}
		c.Runs++
		if r.At > c.LastAt {
			c.LastAt = r.At
		}
		if r.PassHatK == 1 {
			c.CleanRuns++
		}
		for id := range r.Marks {
			r.counted(id, func(ok bool) {
				c.Attempts++
				if ok {
					c.Passed++
				}
			}, func() {})
		}
	}
	out := make([]ConfigStat, 0, len(order))
	for _, k := range order {
		out = append(out, *acc[k])
	}
	rate := func(c ConfigStat) float64 {
		if c.Attempts == 0 {
			return 0
		}
		return float64(c.Passed) / float64(c.Attempts)
	}
	sort.SliceStable(out, func(i, j int) bool { return rate(out[i]) > rate(out[j]) })
	return out
}
