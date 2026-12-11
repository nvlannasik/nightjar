package quantity

import "testing"

func TestParse(t *testing.T) {
	for in, want := range map[string]float64{"128Mi": 128 << 20, "1M": 1e6, " 1.5Gi ": 1.5 * (1 << 30), "250m": 0.25, "3": 3} {
		if got, ok := Parse(in); !ok || got != want {
			t.Errorf("%q: got %v %v, want %v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "Mi", "12Zi", "-1", "1e3", "x"} {
		if _, ok := Parse(in); ok {
			t.Errorf("%q should not parse", in)
		}
	}
}
