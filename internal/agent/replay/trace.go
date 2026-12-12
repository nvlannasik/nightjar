// Package replay plays a recorded investigation back through the Go Investigator and scores it
// against its case (TS src/replay, spec 2026-10-01-harness-trace-design §7–§9). Gates mode only:
// the model's answers and the tool results both come from the trace, so what is tested is the code
// between them — deterministic and free. Tools mode (a live model) is 3f's; the proposal phase runs after the investigation (3e).
package replay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

// Event is one agent_events row as `/api/trace/:thread` returns it (migrations/011). Array order is
// insert order. The payload stays raw, so a field decodes from the recorded bytes: tool schemas keep
// their key order, and a number is never re-formatted on the way in.
type Event struct {
	ThreadTs string                     `json:"thread_ts"`
	Seq      int                        `json:"seq"`
	Kind     string                     `json:"kind"`
	Name     *string                    `json:"name"`
	Outcome  *string                    `json:"outcome"`
	Payload  map[string]json.RawMessage `json:"payload"`
}

// Trace is one investigation run with its delegates' runs and its proposal run.
type Trace struct {
	Thread string  `json:"thread"`
	Events []Event `json:"events"`
}

// Patterns is a must / mustNot pair.
type Patterns struct {
	Must    []string `json:"must"`
	MustNot []string `json:"mustNot"`
}

// ProposalExpect is the action the proposal should carry; nil = no proposal.
type ProposalExpect struct {
	Action *string `json:"action"`
}

// Expect is what a case expects of its replay (spec §8.1). Answer patterns are case-insensitive
// regexes; gates are `name:outcome`.
type Expect struct {
	Answer       *Patterns       `json:"answer"`
	Gates        *Patterns       `json:"gates"`
	Proposal     *ProposalExpect `json:"proposal"`
	AllowDiverge bool            `json:"allowDiverge"`
	// ConfirmedByOncall is the reviewer's answer key, verbatim; not scored.
	ConfirmedByOncall []string `json:"confirmedByOncall"`
}

// Case is a regression case on disk: `<name>/{trace,expect}.json`.
type Case struct {
	Name   string
	Trace  Trace
	Expect Expect
}

// ReadCase reads the case directory name from fsys (replay/cases.FS in tests). expect.json is decoded
// strictly: a field TS starts scoring must fail here loudly, not be ignored.
func ReadCase(fsys fs.FS, name string) (Case, error) {
	c := Case{Name: name}
	for _, f := range []struct {
		file   string
		out    any
		strict bool
	}{{"trace.json", &c.Trace, false}, {"expect.json", &c.Expect, true}} {
		b, err := fs.ReadFile(fsys, path.Join(name, f.file))
		if err != nil {
			return Case{}, err
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		if f.strict {
			dec.DisallowUnknownFields()
		}
		if err := dec.Decode(f.out); err != nil {
			return Case{}, fmt.Errorf("%s/%s: %w", name, f.file, err)
		}
	}
	return c, nil
}

// str is a string payload field; absent, null or not a string reads as "" (JS falsy).
func (e Event) str(key string) string {
	var s string
	_ = json.Unmarshal(e.Payload[key], &s)
	return s
}

// decode decodes a payload field into out; absent leaves out untouched.
func (e Event) decode(key string, out any) error {
	raw, ok := e.Payload[key]
	if !ok {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func isSub(thread string) bool { return strings.Contains(thread, "/sub-") }

func (e Event) parentStart() bool { return e.Kind == "start" && !isSub(e.ThreadTs) }

// SelectRun narrows a thread's events to ONE investigation run ("" = the latest). A thread holds
// several (the alert, then every follow-up mention), and each run's delegates and proposal are runs
// of their own, so the association is by write order: a delegate's run is flushed before its parent's,
// and the proposal run starts after the parent's ended. Rows with no run id (gates the app records
// after the run was flushed) belong to no run.
func SelectRun(events []Event, runID string) (Trace, error) {
	chosen := -1
	for i, e := range events {
		if e.parentStart() && e.str("phase") == "investigate" && (runID == "" || e.str("run") == runID) {
			chosen = i
			if runID != "" {
				break
			}
		}
	}
	if chosen < 0 {
		if runID != "" {
			return Trace{}, fmt.Errorf("no investigation run %s in this trace", runID)
		}
		return Trace{}, errors.New("no investigation run in this trace")
	}
	run := events[chosen].str("run")
	keep := runsOf(events, run)
	var out []Event
	for _, e := range events {
		if r := e.str("run"); r != "" && keep[r] {
			out = append(out, e)
		}
	}
	return Trace{Thread: events[chosen].ThreadTs, Events: out}, nil
}

// runsOf is run plus its delegates (sub-thread runs between the previous parent run and this one)
// and its proposal (the next parent run, when it is a proposal and not the next investigation).
func runsOf(events []Event, run string) map[string]bool {
	first, last := -1, -1
	for i, e := range events {
		if e.str("run") == run {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	floor := -1
	for i := first - 1; i >= 0; i-- {
		if r := events[i].str("run"); !isSub(events[i].ThreadTs) && r != "" && r != run {
			floor = i
			break
		}
	}
	keep := map[string]bool{run: true}
	for _, e := range events[floor+1 : first] {
		if r := e.str("run"); isSub(e.ThreadTs) && r != "" {
			keep[r] = true
		}
	}
	for _, e := range events[last+1:] {
		if e.parentStart() {
			if e.str("phase") == "proposal" {
				keep[e.str("run")] = true
			}
			break
		}
	}
	return keep
}
