package mcpserver

import "testing"

func TestRegistryHidesWriteToolsUnlessEnabled(t *testing.T) {
	tools := []Tool{{Name: "r1"}, {Name: "w1", Write: true}, {Name: "r2"}}
	off := NewRegistry(false, tools...)
	if got := names(off.List()); got != "r1,r2" {
		t.Errorf("write off: %s", got)
	}
	if _, ok := off.Find("w1"); ok {
		t.Error("a disabled write tool must not be found")
	}
	if !off.WriteNames()["w1"] || off.WriteNames()["r1"] {
		t.Errorf("WriteNames = %v", off.WriteNames())
	}
	on := NewRegistry(true, tools...)
	if got := names(on.List()); got != "r1,w1,r2" {
		t.Errorf("write on keeps declaration order: %s", got)
	}
	if _, ok := on.Find("w1"); !ok {
		t.Error("enabled write tool must be found")
	}
}

func names(ts []Tool) string {
	s := ""
	for i, t := range ts {
		if i > 0 {
			s += ","
		}
		s += t.Name
	}
	return s
}
