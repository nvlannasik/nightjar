package mcpserver

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/pkg/response"
)

// Normalize re-encodes upstream JSON the way JSON.stringify(JSON.parse(raw)) would print it:
// the upstream's key order and number literals stay, string escapes become the canonical ones
// (Go services escape < > & as <…, JavaScript does not).
func Normalize(raw []byte) (json.RawMessage, error) { return Passthrough(raw, nil) }

// Passthrough is Normalize plus `{...obj, ...extra}`: extra (a struct or map, marshalled in its
// own order) is appended to the upstream object; a key already there keeps its position.
func Passthrough(raw []byte, extra any) (json.RawMessage, error) {
	if extra == nil {
		out, err := normalizeStream(raw)
		if err != nil {
			return nil, fmt.Errorf("unexpected response: %w", err)
		}
		return out, nil
	}
	tree, err := decodeOrdered(raw)
	if err != nil {
		return nil, fmt.Errorf("unexpected response: %w", err)
	}
	if extra != nil {
		o, ok := tree.(*orderedObj)
		if !ok {
			return nil, fmt.Errorf("unexpected response: expected a JSON object")
		}
		eb, err := response.Marshal(extra)
		if err != nil {
			return nil, err
		}
		et, err := decodeOrdered(eb)
		if err != nil {
			return nil, err
		}
		eo, _ := et.(*orderedObj)
		for _, k := range eo.keys {
			if _, has := o.vals[k]; !has {
				o.keys = append(o.keys, k)
			}
			o.vals[k] = eo.vals[k]
		}
	}
	return response.Marshal(tree)
}

// JSTime marshals like a JavaScript Date through JSON.stringify: toISOString() with
// milliseconds, UTC, and null for the zero time (an Invalid Date).
type JSTime struct{ time.Time }

const jsISO = "2006-01-02T15:04:05.000Z"

// MarshalJSON implements json.Marshaler.
func (t JSTime) MarshalJSON() ([]byte, error) {
	if t.IsZero() {
		return []byte("null"), nil
	}
	return []byte(`"` + t.UTC().Format(jsISO) + `"`), nil
}

// ISOFromMillis is `new Date(ms).toISOString()`, or "" for a non-finite ms.
func ISOFromMillis(ms float64) string {
	if math.IsNaN(ms) || math.IsInf(ms, 0) {
		return ""
	}
	return time.UnixMilli(int64(ms)).UTC().Format(jsISO)
}

// spaceDate is the legacy "YYYY-MM-DD HH:MM[:SS[.fff]] [zone]" form V8's Date.parse accepts
// (an LLM sends it often). Zone: Z, +hh, +hh:mm or +hhmm; none means the server's local time.
var spaceDate = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2}) +(\d{2}):(\d{2})(?::(\d{2})(?:\.(\d+))?)? *([Zz]|[+-]\d{2}(?::?\d{2})?)?$`)

// ParseJSDate is Date.parse in milliseconds (NaN when unparseable): RFC3339, the ISO date and
// date-time shapes, and the space-separated form. A date alone is UTC; a date-time without a
// zone is the server's local time, as in V8 (UTC in the container).
func ParseJSDate(s string) float64 {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return float64(t.UnixMilli())
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return float64(t.UnixMilli())
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return float64(t.UnixMilli())
		}
	}
	return parseSpaceDate(s)
}

func parseSpaceDate(s string) float64 {
	m := spaceDate.FindStringSubmatch(s)
	if m == nil {
		return math.NaN()
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	if n(2) < 1 || n(2) > 12 || n(3) < 1 || n(3) > 31 || n(4) > 24 || n(5) > 59 || n(6) > 59 || (n(4) == 24 && n(5)+n(6) > 0) {
		return math.NaN()
	}
	ms := 0
	if frac := (m[7] + "000")[:3]; m[7] != "" {
		ms, _ = strconv.Atoi(frac)
	}
	loc := time.Local
	if z := m[8]; z != "" {
		loc = time.UTC
		if z[0] == '+' || z[0] == '-' {
			digits := strings.ReplaceAll(z[1:], ":", "")
			h, _ := strconv.Atoi(digits[:2])
			mi := 0
			if len(digits) == 4 {
				mi, _ = strconv.Atoi(digits[2:])
			}
			off := h*3600 + mi*60
			if z[0] == '-' {
				off = -off
			}
			loc = time.FixedZone("", off)
		}
	}
	return float64(time.Date(n(1), time.Month(n(2)), n(3), n(4), n(5), n(6), ms*1e6, loc).UnixMilli())
}

// JSNumber is Number(v) for a decoded JSON value: NaN when absent, 0 for null, strings parsed
// (blank is 0), true/false as 1/0.
func JSNumber(raw json.RawMessage) float64 {
	s := strings.TrimSpace(string(raw))
	switch {
	case s == "":
		return math.NaN()
	case s == "null" || s == "false":
		return 0
	case s == "true":
		return 1
	case s[0] == '"':
		var str string
		if json.Unmarshal(raw, &str) != nil {
			return math.NaN()
		}
		if str = strings.TrimSpace(str); str == "" {
			return 0
		}
		s = str
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return math.NaN()
	}
	return f
}
