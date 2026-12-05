package mcpserver

import (
	"encoding/json"
	"fmt"
	"math"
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

// ParseJSDate is Date.parse in milliseconds (NaN when unparseable) for the formats the tools
// document: RFC3339 and the ISO date / date-time shapes JavaScript accepts, read as UTC.
func ParseJSDate(s string) float64 {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return float64(t.UnixMilli())
		}
	}
	return math.NaN()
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
