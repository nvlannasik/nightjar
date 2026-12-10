package loop

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/subagent"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// delegation is the real DelegateRunner (TS `runDelegates` + the tool offer): the lead hands up to
// MaxFanout hypotheses to delegates, each a full Investigate again — never a second loop — and every
// call comes back as one tool_result.
type delegation struct {
	i   *Investigator
	cfg config.Subagents
}

// Offer adds the delegate tool to a lead that is offered it (depth 0, no tool budget).
func (d *delegation) Offer(tools []wire.ToolDefinition, depth, maxToolRounds int) []wire.ToolDefinition {
	return subagent.WithDelegateTool(tools, d.cfg, depth, maxToolRounds)
}

// Run answers every delegate call of a round. Depth is fixed at 1: a delegate that calls the tool
// anyway (it is not offered it) is refused rather than run. The delegates run in parallel, each under
// the lead's ctx (cluster, route and its escalation flag), a thread id of its own and the lead's
// deadline minus the reserve; results land in call order. sawLogLines is whether any delegate's log
// call returned lines, read from its memo before the memo is dropped.
func (d *delegation) Run(ctx context.Context, rc *RunCtx, calls []wire.ContentBlock) (results []wire.ContentBlock, sawLogLines bool) {
	if rc.Depth > 0 {
		for _, c := range calls {
			results = append(results, toolResult(c.ID, delegateUnavailable))
		}
		return results, false
	}
	run, overflow := subagent.CapFanout(calls, d.cfg.MaxFanout)
	if len(overflow) > 0 {
		logger.FromContext(ctx).Info(fmt.Sprintf("%d delegates requested, fan-out cap is %d — refusing the rest", len(calls), d.cfg.MaxFanout))
	}
	cutoff := subagent.ChildDeadline(rc.Deadline)
	type outcome struct {
		block wire.ContentBlock
		saw   bool
	}
	outs := make([]outcome, len(run))
	var wg sync.WaitGroup
	for n, call := range run {
		wg.Go(func() {
			outs[n].block, outs[n].saw = d.one(ctx, rc, call, n+1, cutoff)
		})
	}
	wg.Wait()
	for _, o := range outs {
		results = append(results, o.block)
		sawLogLines = sawLogLines || o.saw
	}
	return append(results, overflow...), sawLogLines
}

// one runs one delegate. It never returns without a tool_result for the call, a panic included.
func (d *delegation) one(ctx context.Context, rc *RunCtx, call wire.ContentBlock, n int, cutoff time.Time) (block wire.ContentBlock, saw bool) {
	i := d.i
	log := logger.FromContext(ctx)
	// First: everything below, the hypothesis read, the clock and the gate write included, may panic.
	defer func() {
		if r := recover(); r != nil {
			log.Error(fmt.Sprintf("← delegate %d panicked: %v", n, r))
			block, saw = d.failed(call.ID, fmt.Sprint(r)), false
		}
	}()
	hypothesis := subagent.HypothesisOf(call)
	if hypothesis == "" {
		return toolResult(call.ID, "Error: delegate_investigation needs a non-empty `hypothesis` — state the claim to test."), false
	}
	if !i.d.Now().Before(cutoff) {
		log.Warn("delegate refused — less than the reserve left before the investigation deadline")
		i.d.Recorder.Gate(ctx, rc.ThreadID, "delegate", "refused", "", nil)
		return toolResult(call.ID, "Error: not enough time left in this investigation's budget to delegate. Answer with the evidence already gathered."), false
	}
	sub := subagent.SubThreadID(rc.ThreadID, n)
	start := i.d.Now()
	log.Info(fmt.Sprintf("→ delegate %s: %s", sub, jsstr.Truncate(hypothesis, 160)))
	// A sub-thread is scratch space: nothing reads it after the findings come back.
	defer i.dropSub(ctx, sub)
	findings, err := i.Investigate(ctx, sub, subagent.DelegateMarker+"\n"+hypothesis, InvestigateOptions{
		MaxToolRounds: &d.cfg.ToolRounds, MaxIterations: &d.cfg.MaxIterations, Deadline: cutoff, Depth: 1,
		// Playbooks are selected from the hypothesis, not from the parent's alert text.
		Trigger: hypothesis,
	})
	if err != nil {
		log.Error(fmt.Sprintf("← delegate %s failed (%dms): %v", sub, i.d.Now().Sub(start).Milliseconds(), err))
		return d.failed(call.ID, err.Error()), false
	}
	log.Info(fmt.Sprintf("← delegate %s ok (%dms, %d chars)", sub, i.d.Now().Sub(start).Milliseconds(), len(findings)))
	// Read before the deferred drop.
	return toolResult(call.ID, "[delegate: "+hypothesis+"]\n"+findings), MemoSawLogLines(i.memos.Settled(sub))
}

func (d *delegation) failed(id, detail string) wire.ContentBlock {
	return toolResult(id, "Error: this delegated investigation failed ("+detail+"). Continue without it and say in your answer that this hypothesis was not tested.")
}

// dropSub forgets a delegate's memory, playbooks and memo. The memory write is bounded and detached
// from a cancelled run.
func (i *Investigator) dropSub(ctx context.Context, sub string) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := i.d.Memory.Clear(wctx, sub); err != nil {
		logger.FromContext(ctx).Warn(fmt.Sprintf("delegate %s memory cleanup failed: %v", sub, err))
	}
	i.threads.Delete(sub)
	i.memos.drop(sub)
}
