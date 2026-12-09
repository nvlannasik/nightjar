package trace

import "testing"

func TestCleanDeep(t *testing.T) {
	in := map[string]any{
		"a": "x\x00y\xffz",
		"b": []any{"\x00", map[string]any{"c": "ok\xc3"}, 3.5, nil, true},
	}
	out := CleanDeep(in).(map[string]any)
	if out["a"] != "xy�z" {
		t.Fatalf("%q", out["a"])
	}
	b := out["b"].([]any)
	if b[0] != "" || b[1].(map[string]any)["c"] != "ok�" || b[2] != 3.5 || b[3] != nil || b[4] != true {
		t.Fatalf("%v", b)
	}
	if in["a"] != "x\x00y\xffz" {
		t.Fatal("input mutated")
	}
}

func TestMaxResultCharsIsHalfAMebi(t *testing.T) {
	if MaxResultChars != 512*1024 || InsertChunk != 500 || RunRetentionDays != 30 || GateRetentionDays != 180 {
		t.Fatal("constants")
	}
}
