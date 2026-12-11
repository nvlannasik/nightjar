package jsstr

import "time"

// ISOString is Date.prototype.toISOString: UTC, millisecond precision, "Z".
// shortcut: years outside 0000–9999 print as Go writes them, not JS's ±YYYYYY form; no stored or
// alert time reaches them.
func ISOString(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
