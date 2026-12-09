package llm

import (
	"bytes"
	"encoding/json"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var jsDecimal = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)

// jsNumber is JS Number(s) for a string: ok=false is NaN. Accepts the 0x/0o/0b integer forms and
// ±Infinity, which ParseFloat rejects or reads differently, and refuses the "1_000" / "NaN" /
// hex-float forms it would take. An empty string is 0, as in JS.
func jsNumber(s string) (float64, bool) {
	s = jsstr.Trim(s)
	switch s {
	case "":
		return 0, true
	case "Infinity", "+Infinity":
		return math.Inf(1), true
	case "-Infinity":
		return math.Inf(-1), true
	}
	if len(s) > 2 && s[0] == '0' {
		base := map[byte]int{'x': 16, 'X': 16, 'o': 8, 'O': 8, 'b': 2, 'B': 2}[s[1]]
		if base != 0 {
			// ParseUint fails with ErrRange past 2^64; JS keeps going as a float, so go via big digits.
			f := 0.0
			for _, c := range s[2:] {
				d, err := strconv.ParseUint(string(c), base, 8)
				if err != nil {
					return 0, false
				}
				f = f*float64(base) + float64(d)
			}
			return f, true
		}
	}
	if !jsDecimal.MatchString(s) {
		return 0, false
	}
	f, _ := strconv.ParseFloat(s, 64) // ErrRange returns ±Inf, as JS does
	return f, true
}

// jsQuote is JSON.stringify(string): no HTML escaping, and U+2028/2029 left raw.
func jsQuote(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	out := strings.TrimSuffix(b.String(), "\n")
	return strings.NewReplacer("\\u2028", "\u2028", "\\u2029", "\u2029").Replace(out)
}
