package vm

import (
	"math"
	"strconv"
	"strings"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// The tool arguments come from the model as JSON, so each one is read the way the TS tool reads it:
// String(x ?? ""), Number(x), typeof x === "number".

// jsString is `String(v ?? "")` for a JSON value.
func jsString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return jsstr.NumberString(x)
	case bool:
		return strconv.FormatBool(x)
	}
	return "[object Object]" // arrays and objects: never a valid host or unit, whatever the text
}

// jsNumber is `Number(v)` for a JSON value; NaN where JS gives NaN.
func jsNumber(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case bool:
		if x {
			return 1
		}
		return 0
	case string:
		s := jsstr.Trim(x)
		if s == "" {
			return 0
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return math.NaN()
		}
		return f
	}
	if v == nil {
		return 0 // Number(null); a missing key is undefined, NaN: both fall to the default below
	}
	return math.NaN()
}

// nodeArg is the node name every host tool takes: `node`, else `host`, trimmed and lower-cased.
func nodeArg(in map[string]any) string {
	v, ok := in["node"]
	if !ok || v == nil {
		v = in["host"]
	}
	return strings.ToLower(jsstr.Trim(jsString(v)))
}

// clusterArg is the asked cluster: the `cluster` argument, else the run's bound one.
func clusterArg(in map[string]any, bound string) string {
	if c := strings.ToLower(jsstr.Trim(jsString(in["cluster"]))); c != "" {
		return c
	}
	return bound
}

// placeCluster is `got.cluster ?? (asked === local ? local : null)`.
func placeCluster(host *SnapshotCandidate, asked, local string) *string {
	if host.Cluster != nil {
		return host.Cluster
	}
	if asked == local && local != "" {
		return &local
	}
	return nil
}
