package replay

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// ev is one row as /api/trace returns it; run "" is a row with no run (null).
func ev(thread, run, kind string, extra map[string]any) Event {
	p := map[string]json.RawMessage{"run": json.RawMessage(`null`)}
	if run != "" {
		p["run"], _ = json.Marshal(run)
	}
	for k, v := range extra {
		p[k], _ = json.Marshal(v)
	}
	return Event{ThreadTs: thread, Kind: kind, Payload: p}
}

func inv(thread, run string) Event {
	return ev(thread, run, "start", map[string]any{"phase": "investigate"})
}

// One thread in insert order: an alert run with a delegate and a proposal, a standalone post-run
// gate, then a follow-up mention with its own delegate.
const T = "1.1"

var threadEvents = []Event{
	inv(T+"/sub-1", "d1"), ev(T+"/sub-1", "d1", "end", nil),
	inv(T, "a"), ev(T, "a", "llm", nil), ev(T, "a", "end", nil),
	ev(T, "", "gate", nil), // rca-structure, written after the run
	ev(T, "p", "start", map[string]any{"phase": "proposal"}), ev(T, "p", "end", nil),
	inv(T+"/sub-1", "d2"), ev(T+"/sub-1", "d2", "end", nil),
	inv(T, "b"), ev(T, "b", "end", nil),
}

func runs(t Trace) []string {
	var out []string
	for _, e := range t.Events {
		if r := e.str("run"); !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

func TestSelectRunLatestByDefaultWithOnlyItsDelegate(t *testing.T) {
	tr, err := SelectRun(threadEvents, "")
	if err != nil {
		t.Fatal(err)
	}
	if tr.Thread != T || !slices.Equal(runs(tr), []string{"d2", "b"}) {
		t.Errorf("thread %q runs %v, want %q [d2 b]", tr.Thread, runs(tr), T)
	}
}

func TestSelectRunEarlierRunBringsDelegateAndProposal(t *testing.T) {
	tr, err := SelectRun(threadEvents, "a")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(runs(tr), []string{"d1", "a", "p"}) {
		t.Errorf("runs %v, want [d1 a p]", runs(tr))
	}
	for _, e := range tr.Events {
		if e.str("run") == "" {
			t.Error("a standalone gate row is not part of a run")
		}
	}
}

func TestSelectRunUnknownOrNoInvestigationIsAnError(t *testing.T) {
	if _, err := SelectRun(threadEvents, "nope"); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("unknown run: %v", err)
	}
	only := []Event{ev(T, "p", "start", map[string]any{"phase": "proposal"})}
	if _, err := SelectRun(only, ""); err == nil || !strings.Contains(err.Error(), "no investigation") {
		t.Errorf("no investigation: %v", err)
	}
}

// A field TS starts scoring must fail loudly here, not be silently ignored.
func TestReadCaseDecodesExpectStrictly(t *testing.T) {
	fsys := fstest.MapFS{
		"c/trace.json":  {Data: []byte(`{"thread":"1.1","events":[],"recordedBy":"ts"}`)},
		"c/expect.json": {Data: []byte(`{"answer":{"must":["x"]},"proposal":{"action":null}}`)},
	}
	if _, err := ReadCase(fsys, "c"); err != nil {
		t.Fatalf("known fields: %v", err)
	}
	fsys["c/expect.json"] = &fstest.MapFile{Data: []byte(`{"answer":{"must":["x"]},"severity":"High"}`)}
	if _, err := ReadCase(fsys, "c"); err == nil || !strings.Contains(err.Error(), "severity") {
		t.Errorf("unknown expect field: %v", err)
	}
}
