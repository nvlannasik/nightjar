package prometheus

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
)

// What an EMPTY PromQL vector means (utils/prometheus/index.ts): the same answer for a metric
// name that does not exist and for "no series crossed this threshold", so name which it was.
// Only a name followed by `{` or `[` is treated as a metric; a bare `up == 0` gets no note.
var (
	selector   = regexp.MustCompile(`([a-zA-Z_:][a-zA-Z0-9_:]*)\s*[{[]`)
	comparison = regexp.MustCompile(`[<>]=?|==|!=`)
	filters    = regexp.MustCompile(`\{[^}]*\}|\[[^\]]*\]`)
	unixTime   = regexp.MustCompile(`^\d+(\.\d+)?$`)
)

// futureSkewSeconds is the clock drift allowed before a `time` counts as the future.
const futureSkewSeconds = 60

func metricsInQuery(query string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range selector.FindAllStringSubmatch(query, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

func hasComparison(query string) bool {
	return comparison.MatchString(filters.ReplaceAllString(query, ""))
}

// nearMisses: a known name holding every `_`/`:`-separated token of the unknown one, in order.
// Three at most.
func nearMisses(unknown string, known []string) []string {
	tokens := strings.FieldsFunc(unknown, func(r rune) bool { return r == '_' || r == ':' })
	var out []string
	for _, name := range known {
		at, ok := 0, true
		for _, t := range tokens {
			i := strings.Index(name[at:], t)
			if i < 0 {
				ok = false
				break
			}
			at += i + len(t)
		}
		if ok && name != unknown {
			out = append(out, name)
		}
		if len(out) == 3 {
			break
		}
	}
	return out
}

// futureTimeNote is "" unless an instant-query `time` is more than a minute ahead of now: then
// Prometheus finds no samples and the empty vector reads like "nothing is failing".
func futureTimeNote(at string, nowMs float64) string {
	t := strings.TrimSpace(at)
	var secs float64
	if unixTime.MatchString(t) {
		secs, _ = strconv.ParseFloat(t, 64)
	} else {
		secs = mcpserver.ParseJSDate(t) / 1000
	}
	ahead := secs - nowMs/1000
	if math.IsNaN(ahead) || math.IsInf(ahead, 0) || ahead <= futureSkewSeconds {
		return ""
	}
	return fmt.Sprintf("`time` %s is %d min in the future, where Prometheus has no samples — "+
		"this was evaluated at now instead. Omit `time` to query now.", at, int(math.Floor(ahead/60+0.5)))
}

// emptyVectorNote's field order is the TS object literal's.
type emptyVectorNote struct {
	EmptyResult    string   `json:"emptyResult"`
	UnknownMetrics []string `json:"unknownMetrics,omitempty"`
	DidYouMean     []string `json:"didYouMean,omitempty"`
	Note           string   `json:"note"`
}

// explainEmptyVector is nil when the query names no selector we can check.
func explainEmptyVector(query string, known []string) *emptyVectorNote {
	names := metricsInQuery(query)
	if len(names) == 0 {
		return nil
	}
	have := make(map[string]bool, len(known))
	for _, k := range known {
		have[k] = true
	}
	var unknown []string
	for _, n := range names {
		if !have[n] {
			unknown = append(unknown, n)
		}
	}
	if len(unknown) > 0 {
		return unknownMetricNote(unknown, known)
	}
	note := "Every metric in this query exists, but no series matched these label matchers in this window. Check " +
		"the label values (a `service`, `namespace` or `job` spelled differently), or drop matchers until " +
		"something returns, before concluding there is no data."
	if hasComparison(query) {
		note = "Every metric in this query exists. The expression compares against a threshold, so an empty result " +
			"means no series crossed it — which can itself be the answer. To see the actual values, re-run it " +
			"without the comparison."
	}
	return &emptyVectorNote{EmptyResult: "no_series_match", Note: note}
}

func unknownMetricNote(unknown, known []string) *emptyVectorNote {
	var didYouMean []string
	seen := map[string]bool{}
	for _, u := range unknown {
		for _, m := range nearMisses(u, known) {
			if !seen[m] {
				seen[m] = true
				didYouMean = append(didYouMean, m)
			}
		}
	}
	note := "`" + strings.Join(unknown, "`, `") + "` does not exist in this Prometheus. This empty result " +
		"means the metric NAME is wrong — not that the value is zero, and not that anything is healthy. "
	if len(didYouMean) > 0 {
		note += "Did you mean `" + strings.Join(didYouMean, "` or `") + "`? "
	}
	note += "prometheus_list_metric_names lists every name that exists."
	return &emptyVectorNote{EmptyResult: "unknown_metric", UnknownMetrics: unknown, DidYouMean: didYouMean, Note: note}
}
