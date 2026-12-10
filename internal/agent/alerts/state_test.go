package alerts

import "testing"

func held(name string, labels string) string {
	return `{"groups":[{"groupLabels":{},"alerts":[{"name":"` + name + `","status":"suppressed","labels":` + labels + `}]}]}`
}

func TestStateOf(t *testing.T) {
	cases := []struct {
		name, raw, alert, ns, cl string
		want                     State
	}{
		{"every status is firing, silenced most of all", held("A", `{"namespace":"p"}`), "A", "p", "", StateFiring},
		{"absent is cleared", `{"groups":[]}`, "A", "p", "", StateCleared},
		{"other name is cleared", held("B", `{}`), "A", "", "", StateCleared},
		{"no alertname is none", held("A", `{}`), "", "", "", StateNone},
		{"not json is unknown", "nope", "A", "", "", StateUnknown},
		{"no groups array is unknown", `{"summary":{}}`, "A", "", "", StateUnknown},
		{"null is unknown", `null`, "A", "", "", StateUnknown},
		{"a different namespace is not evidence", held("A", `{"namespace":"q"}`), "A", "p", "", StateCleared},
		{"a record with no namespace still counts", held("A", `{}`), "A", "p", "", StateFiring},
		{"no namespace to compare", held("A", `{"namespace":"q"}`), "A", "", "", StateFiring},
		{"a different cluster is not evidence", held("A", `{"cluster":"dev"}`), "A", "", "stg", StateCleared},
		{"same cluster", held("A", `{"cluster":"stg"}`), "A", "", "stg", StateFiring},
		{"a record with no cluster still counts", held("A", `{}`), "A", "", "stg", StateFiring},
		{"junk entries are skipped", `{"groups":[1,{"alerts":"x"},{"alerts":[null,3]}]}`, "A", "", "", StateCleared},
	}
	for _, c := range cases {
		if got := StateOf(c.raw, c.alert, c.ns, c.cl); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
