package jsstr

import "testing"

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
