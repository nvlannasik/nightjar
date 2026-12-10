package jsstr

import (
	"regexp"
	"testing"
)

func TestLen16(t *testing.T) {
	for _, c := range []struct {
		s string
		n int
	}{{"", 0}, {"abc", 3}, {"café", 4}, {"日本語", 3}, {"😀", 2}, {"a😀b", 4}, {"👨‍👩‍👧", 8}} {
		if got := Len16(c.s); got != c.n {
			t.Errorf("Len16(%q) = %d, want %d", c.s, got, c.n)
		}
	}
}

func TestCut16(t *testing.T) {
	for _, c := range []struct {
		s    string
		n    int
		want string
	}{
		{"abcdef", 3, "abc"},
		{"abc", 10, "abc"},
		{"日本語", 2, "日本"},
		{"a😀b", 2, "a"}, // JS would return "a" + a lone high surrogate; Go cuts before the pair
		{"a😀b", 3, "a😀"},
		{"abc", 0, ""},
	} {
		if got := Cut16(c.s, c.n); got != c.want {
			t.Errorf("Cut16(%q,%d) = %q, want %q", c.s, c.n, got, c.want)
		}
	}
}

func TestTail16(t *testing.T) {
	for _, c := range []struct {
		s    string
		n    int
		want string
	}{
		{"abcdef", 3, "def"},
		{"abc", 10, "abc"},
		{"a😀b", 2, "b"}, // JS would return a lone low surrogate + "b"; the pair is dropped whole
		{"a😀b", 3, "😀b"},
		{"abc", 0, ""},
	} {
		if got := Tail16(c.s, c.n); got != c.want {
			t.Errorf("Tail16(%q,%d) = %q, want %q", c.s, c.n, got, c.want)
		}
	}
}

func TestIsSpaceIsTheJSSet(t *testing.T) {
	for _, r := range []rune{'\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2000, 0x200a, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff} {
		if !IsSpace(r) {
			t.Errorf("U+%04X should be space", r)
		}
	}
	for _, r := range []rune{0x85, 0x200b, 'a', 0} {
		if IsSpace(r) {
			t.Errorf("U+%04X should not be space", r)
		}
	}
	if got := Trim("\ufeff \u00a0x y\u3000\n"); got != "x y" {
		t.Errorf("Trim = %q", got)
	}
	if got := Trim("\u0085x\u0085"); got != "\u0085x\u0085" {
		t.Errorf("NEL must survive Trim, got %q", got)
	}
	re := regexp.MustCompile(`^[` + SpaceClass + `]$`)
	for r := rune(0); r < 0x10000; r++ {
		if re.MatchString(string(r)) != IsSpace(r) {
			t.Fatalf("SpaceClass and IsSpace disagree at U+%04X", r)
		}
	}
}

func TestQuoteLineSeparatorsRaw(t *testing.T) {
	if got := Quote("a\u2028b\u2029"); got != "\"a\u2028b\u2029\"" {
		t.Errorf("%q", got)
	}
	if got := Quote(`\u2028`); got != `"\\u2028"` {
		t.Errorf("%q", got)
	}
}
