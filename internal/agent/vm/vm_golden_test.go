package vm

import (
	"encoding/json"
	"testing"
)

func TestSummarizeHistoryMatchesTS(t *testing.T) {
	var cases []struct {
		Name   string
		Node   string
		Hours  int
		Points []StoredPoint
		Want   json.RawMessage
	}
	readGolden(t, "summary", &cases)
	wantCount(t, len(cases), 28)
	for _, c := range cases {
		sameRaw(t, c.Name, SummarizeHistory(c.Node, c.Points, c.Hours), c.Want)
	}
}

func TestHistoryPointOfMatchesTS(t *testing.T) {
	var cases []struct {
		Name string
		Snap map[string]any
		Want json.RawMessage
	}
	readGolden(t, "historypoint", &cases)
	wantCount(t, len(cases), 12)
	for _, c := range cases {
		p := HistoryPointOf(c.Snap)
		if string(c.Want) == "null" {
			if p != nil {
				t.Errorf("%s: got %s, want null", c.Name, asJSON(t, p))
			}
			continue
		}
		// raw bytes: the key order of units and procs is part of the contract (movers ties read it)
		if got := asJSON(t, p); got != string(c.Want) {
			t.Errorf("%s:\n got %s\nwant %s", c.Name, got, c.Want)
		}
	}
}

func TestUnitNameMatchesTS(t *testing.T) {
	var cases []struct {
		Raw  string
		Want *string
	}
	readGolden(t, "unitname", &cases)
	wantCount(t, len(cases), 27)
	for _, c := range cases {
		got, ok := UnitName(c.Raw)
		if ok != (c.Want != nil) || (ok && got != *c.Want) {
			t.Errorf("UnitName(%q) = %q,%v want %v", c.Raw, got, ok, c.Want)
		}
	}
}

func TestRedactSecretsMatchesTS(t *testing.T) {
	var cases []struct{ Raw, Want string }
	readGolden(t, "redact", &cases)
	wantCount(t, len(cases), 32)
	for _, c := range cases {
		if got := RedactSecrets(c.Raw); got != c.Want {
			t.Errorf("RedactSecrets(%q)\n got %q\nwant %q", c.Raw, got, c.Want)
		}
	}
}

func TestShapeSnapshotMatchesTS(t *testing.T) {
	var cases []struct {
		Name    string
		Snap    map[string]any
		Age     int
		Version *string
		Want    json.RawMessage
	}
	readGolden(t, "shape", &cases)
	wantCount(t, len(cases), 21)
	for _, c := range cases {
		v := ""
		if c.Version != nil {
			v = *c.Version
		}
		sameRaw(t, c.Name, ShapeSnapshot("n1", c.Snap, c.Age, v), c.Want)
	}
}

func TestPickHostMatchesTS(t *testing.T) {
	var cases []struct {
		Name    string
		Cands   []SnapshotCandidate
		Node    string
		Cluster *string
		Local   *string
		Want    struct {
			Kind  string
			Name  string
			Names []string
		}
	}
	readGolden(t, "pickhost", &cases)
	wantCount(t, len(cases), 19)
	for _, c := range cases {
		host, amb := PickHost(c.Cands, c.Node, deref(c.Cluster), deref(c.Local))
		switch {
		case host != nil && (c.Want.Kind != "one" || host.Name != c.Want.Name),
			host == nil && amb == nil && c.Want.Kind != "none",
			amb != nil && c.Want.Kind != "many":
			t.Errorf("%s: got %v %v, want %+v", c.Name, host, amb, c.Want)
		}
		for i, a := range amb {
			if c.Want.Kind == "many" && a.Name != c.Want.Names[i] {
				t.Errorf("%s: ambiguous[%d] = %s, want %s", c.Name, i, a.Name, c.Want.Names[i])
			}
		}
		if c.Want.Kind == "many" && len(amb) != len(c.Want.Names) {
			t.Errorf("%s: %d ambiguous, want %d", c.Name, len(amb), len(c.Want.Names))
		}
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
