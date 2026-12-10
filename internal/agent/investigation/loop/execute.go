package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

func toolResult(id, content string) wire.ContentBlock {
	return wire.ContentBlock{Type: "tool_result", ToolUseID: id, Content: content}
}

func inputJSON(input map[string]any) string {
	b, _ := json.Marshal(input)
	return string(b)
}

// slot is one call of a round on its way to a result.
type slot struct {
	block  wire.ContentBlock // the final answer of a refused call
	refuse bool
	entry  *memoEntry
	owner  bool
	served bool // taken from the memo: a repeat
	text   string
	err    error
	ms     int64
}

// executeToolCalls answers every call of a round, in order: a tool_use left without its tool_result is a
// 400 on the next call. TS ran each call's synchronous part (the write and placeholder checks, the memo
// get-then-set) in call order before any await, and the gates and the repeat notice came out the same
// every time. Go keeps that: the refusals and the memo claims run here in call order, the calls and the
// waits run in parallel, and the injection frame, the repeat-call gate and the results are applied in
// call order after they have all finished.
func (i *Investigator) executeToolCalls(ctx context.Context, run *runEnv, calls []wire.ContentBlock) []wire.ContentBlock {
	th := run.rc.ThreadID
	slots := make([]slot, len(calls))
	for n, c := range calls {
		slots[n] = i.plan(ctx, run, c, th)
	}
	var wg sync.WaitGroup
	for n := range slots {
		if slots[n].refuse {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, c := &slots[n], calls[n]
			defer func() {
				if r := recover(); r != nil { // await's memo bookkeeping; callOwned has its own
					s.err = fmt.Errorf("the tool call failed unexpectedly (%v)", r)
					s.served, s.owner = false, false
				}
			}()
			if !s.owner {
				i.await(ctx, run, c, s)
			}
			if s.owner {
				i.callOwned(ctx, run, c, s)
			}
		}()
	}
	wg.Wait()

	out := make([]wire.ContentBlock, len(calls))
	for n, c := range calls {
		out[n] = i.result(ctx, run, c, &slots[n])
	}
	return out
}

// panicResult is the error answer of a call whose handling panicked: the tool_use must still be answered.
func panicResult(ctx context.Context, c wire.ContentBlock, r any) wire.ContentBlock {
	logger.FromContext(ctx).Error(fmt.Sprintf("tool %s panicked: %v", c.Name, r))
	return toolResult(c.ID, fmt.Sprintf("Error: the tool call failed unexpectedly (%v)", r))
}

// plan is a call's synchronous part: refusal, else the memo claim. A panic becomes its error result.
func (i *Investigator) plan(ctx context.Context, run *runEnv, c wire.ContentBlock, th string) (s slot) {
	defer func() {
		if r := recover(); r != nil {
			s = slot{block: panicResult(ctx, c, r), refuse: true}
		}
	}()
	if b, ok := i.refusal(ctx, run, c); ok {
		return slot{block: b, refuse: true}
	}
	e, owner := i.memos.claim(th, ToolCallKey(c.Name, c.Input), WindowOf(c.Input))
	return slot{entry: e, owner: owner}
}

// result is a call's final answer, applied in call order (the repeat-call gate, the injection frame).
func (i *Investigator) result(ctx context.Context, run *runEnv, c wire.ContentBlock, s *slot) (out wire.ContentBlock) {
	defer func() {
		if r := recover(); r != nil {
			out = panicResult(ctx, c, r)
		}
	}()
	switch {
	case s.refuse:
		return s.block
	case s.served:
		logger.FromContext(ctx).Info(fmt.Sprintf("⟲ tool: %s repeat call — served from this investigation's memo (%d chars), not re-run", c.Name, jsstr.Len16(s.text)))
		run.gate(ctx, i.d.Recorder, "repeat-call", "memo", c.Name, nil)
		return toolResult(c.ID, i.guard(ctx, run, RepeatNotice+s.text, c.Name))
	case s.err != nil:
		// Guarded too: an upstream error quotes what it choked on.
		return toolResult(c.ID, i.guard(ctx, run, "Error: "+s.err.Error(), c.Name))
	}
	return toolResult(c.ID, i.guard(ctx, run, s.text, c.Name))
}

// await waits for the call another entry already runs. A failed one is dropped and this call takes its
// own attempt (s.owner turns true); a cancelled run just ends the wait with an error result.
func (i *Investigator) await(ctx context.Context, run *runEnv, c wire.ContentBlock, s *slot) {
	th, key, asked := run.rc.ThreadID, ToolCallKey(c.Name, c.Input), WindowOf(c.Input)
	e := s.entry
	for {
		text, err := e.wait(ctx)
		if err == nil {
			s.served, s.text = true, text
			return
		}
		if ctx.Err() != nil {
			s.err = ctx.Err()
			return
		}
		i.memos.delIf(th, key, e) // it failed; let this call have its own attempt
		if e, s.owner = i.memos.claim(th, key, asked); s.owner {
			s.entry = e
			return
		}
	}
}

// callOwned runs the call this slot owns. The entry is ALWAYS settled, a panic included, or a twin
// waiting on it (and every later identical call) would wait for ever.
func (i *Investigator) callOwned(ctx context.Context, run *runEnv, c wire.ContentBlock, s *slot) {
	log := logger.FromContext(ctx)
	th, key := run.rc.ThreadID, ToolCallKey(c.Name, c.Input)
	start := i.d.Now()
	defer func() {
		if r := recover(); r != nil {
			log.Error(fmt.Sprintf("tool %s panicked: %v", c.Name, r))
			s.text, s.err = "", fmt.Errorf("the tool call failed unexpectedly (%v)", r)
		}
		s.entry.settle(s.text, s.err)
		s.ms = i.d.Now().Sub(start).Milliseconds()
		if s.err != nil {
			i.memos.delIf(th, key, s.entry)
			log.Error(fmt.Sprintf("← tool: %s failed (%dms): %s", c.Name, s.ms, s.err.Error()))
			return
		}
		log.Info(fmt.Sprintf("← tool: %s ok (%dms, %d chars)", c.Name, s.ms, jsstr.Len16(s.text)))
	}()
	log.Info(fmt.Sprintf("→ tool: %s input: %s", c.Name, jsstr.Truncate(inputJSON(c.Input), 500)))
	s.text, s.err = i.d.MCP.CallTool(ctx, c.Name, c.Input)
}

// guard is the trust boundary: every string a tool returns was written by something in the cluster,
// not by the operator. It is the ONLY place raw tool output enters the conversation (a delegate's
// results come back through its own call here), so the injection frame goes on here and nowhere else.
func (i *Investigator) guard(ctx context.Context, run *runEnv, raw, name string) string {
	if i.testGuard != nil {
		i.testGuard(raw)
	}
	framed, hits := guards.FlagInjection(raw, run.toolNames)
	if len(hits) > 0 {
		logger.FromContext(ctx).Warn(fmt.Sprintf("possible prompt injection in %s result [%s] — framed as data, not blocked", name, strings.Join(hits, ", ")))
		run.gate(ctx, i.d.Recorder, "injection", "framed", name, map[string]any{"hits": hits})
	}
	return framed
}

// refusal answers a call that must not run: a write tool (the second layer of the exclusion, the first
// being the filtered tools list) or one carrying a prompt placeholder as its value.
func (i *Investigator) refusal(ctx context.Context, run *runEnv, call wire.ContentBlock) (wire.ContentBlock, bool) {
	log := logger.FromContext(ctx)
	name := call.Name
	for _, d := range run.all {
		if d.Name == name && strings.HasPrefix(d.Description, "[WRITE]") {
			log.Warn("blocked direct write-tool call: " + name)
			run.gate(ctx, i.d.Recorder, "write-blocked", "refused", name, nil)
			return toolResult(call.ID, "Error: write tools require the human approval flow and cannot be called during an investigation."), true
		}
	}
	if ph, ok := PlaceholderIn(call.Input); ok {
		log.Warn(fmt.Sprintf("refused %s: placeholder %s in its input", name, ph))
		run.gate(ctx, i.d.Recorder, "placeholder", "refused", name+": "+ph, nil)
		return toolResult(call.ID, PlaceholderRefusal(ph, run.rc.Opts.Namespace)), true
	}
	return wire.ContentBlock{}, false
}
