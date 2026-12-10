package jsstr

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var jsDecimal = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)

// ToNumber is JS Number(s) for a string: ok=false is NaN. Accepts the 0x/0o/0b integer forms and
// ±Infinity, which ParseFloat rejects or reads differently, and refuses the "1_000" / "NaN" /
// hex-float forms it would take. An empty string is 0, as in JS.
func ToNumber(s string) (float64, bool) {
	s = Trim(s)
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

// Quote is JSON.stringify(string): no HTML escaping, and U+2028/2029 left raw.
func Quote(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return RawLineSeps(strings.TrimSuffix(b.String(), "\n"))
}

// RawLineSeps puts back the U+2028/U+2029 that Go's JSON encoder escapes and JSON.stringify leaves raw.
// A backslash pair is skipped whole, so the text `\u2028` in a string (encoded `\\u2028`) stays as is.
func RawLineSeps(j string) string {
	var b strings.Builder
	for i := 0; i < len(j); {
		switch {
		case strings.HasPrefix(j[i:], `\\`):
			b.WriteString(`\\`)
			i += 2
		case strings.HasPrefix(j[i:], `\u2028`):
			b.WriteString("\u2028")
			i += 6
		case strings.HasPrefix(j[i:], `\u2029`):
			b.WriteString("\u2029")
			i += 6
		default:
			b.WriteByte(j[i])
			i++
		}
	}
	return b.String()
}

// NumberString is JS String(number): shortest round-trip digits, decimal form for exponents in
// [-7, 21), otherwise d.ddde+N; -0 is "0".
func NumberString(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	sign := ""
	if f < 0 {
		sign, f = "-", -f
	}
	e := strconv.FormatFloat(f, 'e', -1, 64) // d.ddde±XX
	mant, exp, _ := strings.Cut(e, "e")
	digits := strings.Replace(mant, ".", "", 1)
	x, _ := strconv.Atoi(exp)
	k, n := len(digits), x+1 // value = 0.digits × 10^n
	switch {
	case k <= n && n <= 21:
		return sign + digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		return sign + digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		return sign + "0." + strings.Repeat("0", -n) + digits
	}
	m := digits[:1]
	if k > 1 {
		m += "." + digits[1:]
	}
	es := "+"
	if n-1 < 0 {
		es = "-"
	}
	return sign + m + "e" + es + strconv.Itoa(int(math.Abs(float64(n-1))))
}
