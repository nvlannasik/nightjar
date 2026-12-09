package jsstr

import (
	"math"
	"testing"
)

func TestNumberString(t *testing.T) {
	for f, want := range map[float64]string{
		0: "0", math.Copysign(0, -1): "0", 1: "1", -5: "-5", 100: "100", 0.1: "0.1", 1.5: "1.5", 12345.678: "12345.678",
		1e21: "1e+21", 1e20: "100000000000000000000", 123456789012345680000: "123456789012345680000",
		1e-7: "1e-7", 0.000001: "0.000001", 1.5e300: "1.5e+300", 1.0000001: "1.0000001", 1788487759: "1788487759",
		-1.5e-9: "-1.5e-9", 2.5e-7: "2.5e-7", math.Inf(1): "Infinity",
	} {
		if got := NumberString(f); got != want {
			t.Errorf("NumberString(%v) = %q, want %q", f, got, want)
		}
	}
}

func TestQuoteIsJSON(t *testing.T) {
	if got, want := Quote("<>& \x7f\x01\b\f\n\"\\/é😀"), "\"<>& \x7f\\u0001\\b\\f\\n\\\"\\\\/é😀\""; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}
