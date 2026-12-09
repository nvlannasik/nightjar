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

// executeToolCalls runs every call of a round in parallel — the k8s, Prometheus and Loki calls are
// independent — and answers each one, in order: a tool_use left without its tool_result is a 400 on
// the next call, so a panicking call is an error result, never a missing one.
func (i *Investigator) executeToolCalls(ctx context.Context, run *runEnv, calls []wire.ContentBlock) []wire.ContentBlock {
	out := make([]wire.ContentBlock, len(calls))
	var wg sync.WaitGroup
	for n, c := range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[n] = i.executeOne(ctx, run, c)
		}()
	}
	wg.Wait()
	return out
}

// guard is the trust boundary: every string a tool returns was written by something in the cluster,
// not by the operator. It is the ONLY place raw tool output enters the conversation (a delegate's
// results come back through its own call here), so the injection frame goes on here and nowhere else.
func (i *Investigator) guard(ctx context.Context, run *runEnv, raw, name string) string {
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

func (i *Investigator) executeOne(ctx context.Context, run *runEnv, call wire.ContentBlock) (res wire.ContentBlock) {
	defer func() {
		if r := recover(); r != nil {
			logger.FromContext(ctx).Error(fmt.Sprintf("tool %s panicked: %v", call.Name, r))
			res = toolResult(call.ID, fmt.Sprintf("Error: the tool call failed unexpectedly (%v)", r))
		}
	}()
	log := logger.FromContext(ctx)
	rec := i.d.Recorder
	th := run.rc.ThreadID
	name, input := call.Name, call.Input

	if refused, ok := i.refusal(ctx, run, call); ok {
		return refused
	}

	// Repeat suppression. The memo holds the in-flight entry, not only the settled value, so two
	// identical calls in the same parallel round collapse onto one request. Only successes stay
	// memoised: a failure that is retried may genuinely succeed.
	key := ToolCallKey(name, input)
	asked := WindowOf(input)
	var entry *memoEntry
	for {
		e, owner := i.memos.claim(th, key, asked)
		if owner {
			entry = e
			break
		}
		text, err := e.wait(ctx)
		if err == nil {
			log.Info(fmt.Sprintf("⟲ tool: %s repeat call — served from this investigation's memo (%d chars), not re-run", name, jsstr.Len16(text)))
			run.gate(ctx, rec, "repeat-call", "memo", name, nil)
			return toolResult(call.ID, i.guard(ctx, run, RepeatNotice+text, name))
		}
		i.memos.delIf(th, key, e) // it failed; let this call have its own attempt
	}

	start := i.d.Now()
	log.Info(fmt.Sprintf("→ tool: %s input: %s", name, truncate(inputJSON(input), 500)))
	text, err := i.d.MCP.CallTool(ctx, name, input)
	entry.settle(text, err)
	ms := i.d.Now().Sub(start).Milliseconds()
	if err != nil {
		i.memos.delIf(th, key, entry)
		log.Error(fmt.Sprintf("← tool: %s failed (%dms): %s", name, ms, err.Error()))
		// Guarded too: an upstream error quotes what it choked on.
		return toolResult(call.ID, i.guard(ctx, run, "Error: "+err.Error(), name))
	}
	log.Info(fmt.Sprintf("← tool: %s ok (%dms, %d chars)", name, ms, jsstr.Len16(text)))
	return toolResult(call.ID, i.guard(ctx, run, text, name))
}
