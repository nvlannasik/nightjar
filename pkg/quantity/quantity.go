// Package quantity parses Kubernetes quantities (TS utils/quantity): binary and decimal suffixes
// mean different things (1Mi = 1048576, 1M = 1000000), and `m` is milli for the CPU fields.
package quantity

import (
	"regexp"

	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

var (
	shape  = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([a-zA-Z]*)$`)
	suffix = map[string]float64{
		"": 1, "m": 1e-3,
		"k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18,
		"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50, "Ei": 1 << 60,
	}
)

// Parse is the quantity in base units; ok=false when v is not one.
func Parse(v string) (float64, bool) {
	m := shape.FindStringSubmatch(jsstr.Trim(v))
	if m == nil {
		return 0, false
	}
	mult, known := suffix[m[2]]
	if !known {
		return 0, false
	}
	n, ok := jsstr.ToNumber(m[1])
	return n * mult, ok
}
