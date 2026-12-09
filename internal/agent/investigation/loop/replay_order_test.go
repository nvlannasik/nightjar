package loop

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/llm"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// recordedRun is one TS-recorded investigation (devops-ai-agent/replay/cases, the investigate run
// only, trimmed to what the loop reads): the LLM turns in order, each tool call, the gates and the
// answer that left.
type recordedRun struct {
	Thread string `json:"thread"`
	Events []struct {
		Kind    string  `json:"kind"`
		Name    *string `json:"name"`
		Outcome *string `json:"outcome"`
		Payload struct {
			Opts struct {
				Mode          string  `json:"mode"`
				Trigger       *string `json:"trigger"`
				Namespace     *string `json:"namespace"`
				MaxToolRounds *int    `json:"maxToolRounds"`
			} `json:"opts"`
			Issue      string                `json:"issue"`
			Tools      []wire.ToolDefinition `json:"tools"`
			Content    []wire.ContentBlock   `json:"content"`
			StopReason string                `json:"stopReason"`
			Usage      *wire.TokenUsage      `json:"usage"`
			Input      map[string]any        `json:"input"`
			Result     *string               `json:"result"`
			Error      *string               `json:"error"`
			Answer     string                `json:"answer"`
		} `json:"payload"`
	} `json:"events"`
}

func loadRecorded(t *testing.T, file string) recordedRun {
	t.Helper()
	b, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var rr recordedRun
	if err := json.Unmarshal(b, &rr); err != nil {
		t.Fatal(err)
	}
	return rr
}

// TestRunCallsMatchTSOrder replays a recorded TS run through the Go loop: the model's turns are served
// in order, tool results by ToolCallKey as the replay harness does. The Go run must make the same LLM
// calls (as many, in order, each seeing the tools TS offered), the same tool calls in each round, fire
// the same gates and return the answer TS returned.
func TestRunCallsMatchTSOrder(t *testing.T) {
	for _, file := range []string{"replay_mention.json", "replay_alert_cert.json"} {
		t.Run(file, func(t *testing.T) {
			rr := loadRecorded(t, file)
			start := rr.Events[0].Payload
			var steps []stepFn
			wantRounds := [][]string{nil}
			results := map[string][]recordedResult{}
			var wantGates []string
			var wantAnswer string
			for _, e := range rr.Events[1:] {
				switch e.Kind {
				case "llm":
					steps = append(steps, reply(llm.Response{Response: wire.Response{Content: e.Payload.Content, StopReason: e.Payload.StopReason, Usage: e.Payload.Usage}}))
					wantRounds = append(wantRounds, nil)
				case "tool":
					key := ToolCallKey(*e.Name, e.Payload.Input)
					results[key] = append(results[key], recordedResult{e.Payload.Result, e.Payload.Error})
					wantRounds[len(wantRounds)-1] = append(wantRounds[len(wantRounds)-1], key)
				case "gate":
					wantGates = append(wantGates, *e.Name+":"+*e.Outcome)
				case "end":
					wantAnswer = e.Payload.Answer
				}
			}
			r := newRig(t, steps...)
			r.MCP.defs = start.Tools
			var mu sync.Mutex
			served := map[string]int{}
			gotRounds := make([][]string, len(wantRounds))
			r.MCP.Do = func(_ context.Context, name string, args map[string]any) (string, error) {
				key := ToolCallKey(name, args)
				r.LLM.mu.Lock()
				round := r.LLM.n
				r.LLM.mu.Unlock()
				mu.Lock()
				defer mu.Unlock()
				gotRounds[round] = append(gotRounds[round], key)
				recs := results[key]
				if len(recs) == 0 {
					return "Error: not recorded in this trace (" + name + ")", nil
				}
				res := recs[min(served[key], len(recs)-1)]
				served[key]++
				if res.err != nil {
					return "", &recordedErr{*res.err}
				}
				if res.text == nil {
					return "", nil
				}
				return *res.text, nil
			}
			o := InvestigateOptions{Mode: RunMode(start.Opts.Mode), MaxToolRounds: start.Opts.MaxToolRounds}
			if start.Opts.Trigger != nil {
				o.Trigger = *start.Opts.Trigger
			}
			if start.Opts.Namespace != nil {
				o.Namespace = *start.Opts.Namespace
			}
			got, err := r.Inv.Investigate(context.Background(), rr.Thread, start.Issue, o)
			if err != nil {
				t.Fatal(err)
			}
			if r.LLM.n != len(steps) {
				t.Errorf("LLM calls = %d, TS made %d", r.LLM.n, len(steps))
			}
			for n := range wantRounds {
				slices.Sort(wantRounds[n])
				slices.Sort(gotRounds[n])
				if !slices.Equal(wantRounds[n], gotRounds[n]) {
					t.Errorf("tool calls after LLM call %d:\n got  %q\n want %q", n, gotRounds[n], wantRounds[n])
				}
			}
			if g := r.Sink.gates(); !slices.Equal(g, wantGates) {
				t.Errorf("gates\n got  %v\n want %v", g, wantGates)
			}
			if got != wantAnswer {
				t.Errorf("answer differs from TS\n got  %q\n want %q", got, wantAnswer)
			}
			r.assertAllPaired(t, rr.Thread)
			// the model was offered what TS offered: no write tool, and none once tools were disabled
			for n, tools := range r.LLM.Tools {
				for _, d := range tools {
					if len(d.Description) >= 7 && d.Description[:7] == "[WRITE]" {
						t.Errorf("call %d was offered write tool %s", n+1, d.Name)
					}
				}
			}
		})
	}
}

type recordedResult struct{ text, err *string }
type recordedErr struct{ s string }

func (e *recordedErr) Error() string { return e.s }
