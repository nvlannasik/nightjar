package correlation

import (
	"strings"
	"time"
)

// parseDate is Date.parse for the shapes an Alertmanager sends: RFC3339 with or without fractions,
// a bare date (UTC), and a zone-less date-time (the server's local time, UTC in the container).
// Anything else is unparseable here and dropped, as a NaN is.
func parseDate(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMilli(), true
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UnixMilli(), true
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.UnixMilli(), true
		}
	}
	return 0, false
}

// localeLess is a.localeCompare(b) < 0 for label names ([A-Za-z0-9_]): ICU puts `_` before digits
// before letters, ignores case at the first pass, then puts lowercase first. Other bytes fall back
// to byte order.
func localeLess(a, b string) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if x, y := primary(a[i]), primary(b[i]); x != y {
			return x < y
		}
	}
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	for i := 0; i < len(a); i++ {
		if a[i] != b[i] {
			return a[i] > b[i] // lowercase (higher byte) first
		}
	}
	return false
}

func primary(c byte) int {
	switch {
	case c >= 'A' && c <= 'Z':
		return int(c) + 32 + 100
	case c == '_':
		return 0
	}
	return int(c) + 100
}

// ParseDate is Date.parse (ms) for callers outside the package.
func ParseDate(s string) (int64, bool) { return parseDate(s) }
