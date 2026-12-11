package jsstr

import (
	"testing"
	"time"
)

// new Date(1791886200123).toISOString(), from any zone.
func TestISOString(t *testing.T) {
	at := time.UnixMilli(1791886200123).In(time.FixedZone("WIB", 7*3600))
	if got := ISOString(at); got != "2026-10-13T10:10:00.123Z" {
		t.Fatal(got)
	}
}
