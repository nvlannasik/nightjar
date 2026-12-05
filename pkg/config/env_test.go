package config

import "testing"

func TestBoolOnlyExactTrue(t *testing.T) {
	for v, want := range map[string]bool{"true": true, "TRUE": false, "1": false, "yes": false, "": false} {
		t.Setenv("NJ_B", v)
		if got := Bool("NJ_B"); got != want {
			t.Errorf("Bool(%q)=%v want %v", v, got, want)
		}
	}
}

func TestIntFallsBackOnGarbage(t *testing.T) {
	t.Setenv("NJ_I", "abc")
	if got := Int("NJ_I", 5); got != 5 {
		t.Errorf("garbage: %d", got)
	}
	t.Setenv("NJ_I", "7")
	if got := Int("NJ_I", 5); got != 7 {
		t.Errorf("seven: %d", got)
	}
	if got := Int("NJ_UNSET_I", 5); got != 5 {
		t.Errorf("unset: %d", got)
	}
}

func TestStringDefault(t *testing.T) {
	if got := String("NJ_UNSET_S", "d"); got != "d" {
		t.Errorf("got %q", got)
	}
	t.Setenv("NJ_S", "x")
	if got := String("NJ_S", "d"); got != "x" {
		t.Errorf("got %q", got)
	}
}

func TestListTrimsAndDropsEmpty(t *testing.T) {
	t.Setenv("NJ_L", " a, ,b ,")
	got := List("NJ_L")
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("got %v", got)
	}
	if got := List("NJ_UNSET_L"); got == nil || len(got) != 0 {
		t.Errorf("unset: %#v", got)
	}
}
