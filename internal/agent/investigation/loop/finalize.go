package loop

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// truncate is TS utils/truncate: cut to max UTF-16 units and say how many went.
func truncate(s string, max int) string {
	n := jsstr.Len16(s)
	if n <= max {
		return s
	}
	return fmt.Sprintf("%s...[truncated %d chars]", jsstr.Cut16(s, max), n-max)
}

// FinalizeAnswer is every exit from the investigation loop, so the footer is never missing from the
// paths that matter most. It reads s when CALLED: the counters are the run's final ones. The text
// scrubbers run in TS order — confidence caps, template echo, fabricated note, runbook, [OFFER] —
// each recording its gate, and the trace is ended with the answer that leaves.
func FinalizeAnswer(ctx context.Context, rc *RunCtx, s *RunState, rec GateRecorder, text string) string {
	log := logger.FromContext(ctx)
	durationMs := time.Since(rc.StartedAt).Milliseconds()
	reportComplete(rc, s, durationMs)
	logComplete(log.Info, s, durationMs)

	rated := capConfidence(ctx, rc, s, rec, text)
	filled, dropped := guards.StripTemplateEcho(rated)
	if dropped > 0 {
		log.Info(fmt.Sprintf("dropped %d echoed template placeholder(s) from the answer", dropped))
		rec.Gate(ctx, rc.ThreadID, "template-echo", "dropped", "", map[string]any{"count": dropped})
	}
	// A `[system note]` the MODEL wrote: warn, as it caught the answer claiming work it never did.
	honest, notes := guards.StripFabricatedNote(filled)
	if notes > 0 {
		log.Warn(fmt.Sprintf("dropped %d fabricated [system note] line(s) — the answer claimed an execution that never happened", notes))
		rec.Gate(ctx, rc.ThreadID, "fabricated-note", "dropped", "", map[string]any{"count": notes})
	}
	readOnly, commands := guards.StripMutatingCommands(honest)
	if len(commands) > 0 {
		joined := strings.Join(commands, " | ")
		log.Warn(fmt.Sprintf("dropped %d Runbook line(s) that are not a read-only kubectl/helm/flux command: %s", len(commands), truncate(joined, 300)))
		rec.Gate(ctx, rc.ThreadID, "runbook", "dropped", truncate(joined, 300), map[string]any{"count": len(commands)})
	}
	answer := StripOffer(readOnly)
	if answer != readOnly {
		rec.Gate(ctx, rc.ThreadID, "offer", "stripped", "", nil)
	}
	rec.End(rc.ThreadID, map[string]any{"answer": answer, "ms": durationMs, "llmCalls": s.Iterations, "toolCalls": s.TotalToolCalls})
	return answer
}

func reportComplete(rc *RunCtx, s *RunState, durationMs int64) {
	if rc.Opts.OnComplete == nil {
		return
	}
	m := RunMeta{DurationMs: durationMs, Rounds: s.Iterations, ToolCalls: s.TotalToolCalls}
	if r := s.LastResponse; r != nil {
		m.Backend, m.Model, m.Route, m.Descended = r.Backend, r.Model, r.Route, r.Descended
	}
	rc.Opts.OnComplete(m)
}

func logComplete(info func(string, ...any), s *RunState, durationMs int64) {
	tokens := ""
	if s.TotalUsage.InputTokens == 0 && s.TotalUsage.OutputTokens == 0 {
		// Not "zero tokens": some envelopes report no counts at all, and in=0 read as "caching is broken".
		backend := "this backend"
		if s.LastResponse != nil && s.LastResponse.Backend != "" {
			backend = s.LastResponse.Backend
		}
		tokens = "not reported by " + backend
	} else {
		u := s.TotalUsage
		tokens = fmt.Sprintf("in=%d out=%d cache_read=%d cache_write=%d", u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheCreationTokens)
	}
	info(fmt.Sprintf("Investigation complete in %dms (%d LLM calls, %d tool calls) | total tokens — %s", durationMs, s.Iterations, s.TotalToolCalls, tokens))
}

// capConfidence: an answer that says it could not read the logs cannot also be highly confident, and
// an alert that ran with no cluster read no Kubernetes at all (multi-cluster) so it cannot be above Low.
func capConfidence(ctx context.Context, rc *RunCtx, s *RunState, rec GateRecorder, text string) string {
	log := logger.FromContext(ctx)
	logRated, capped := guards.CapConfidence(text, s.SawLogLines)
	_, bound, set := cluster.Current(ctx)
	unbound := rc.Mode == ModeAlert && rc.Depth == 0 && set && !bound && rc.Opts.VM == nil
	rated, clusterCapped := logRated, false
	if unbound {
		rated, clusterCapped = guards.CapForUnboundCluster(logRated)
	}
	if clusterCapped {
		log.Info("capped Confidence → Low — the alert names no known cluster")
		rec.Gate(ctx, rc.ThreadID, "cluster-cap", "capped", "", nil)
	}
	if capped {
		log.Info("capped Confidence: High → Medium — the answer reports no logs")
		rec.Gate(ctx, rc.ThreadID, "confidence-cap", "capped", "", nil)
	} else if guards.ParseConfidence(text) == "high" {
		// Written down so the next "why did the cap decline" can be settled from one line.
		log.Info(fmt.Sprintf("Confidence: High kept — sawLogLines=%t admitsLogGap=%t", s.SawLogLines, guards.AdmitsLogGap(text)))
		rec.Gate(ctx, rc.ThreadID, "confidence-cap", "kept-high", fmt.Sprintf("sawLogLines=%t", s.SawLogLines), nil)
	}
	return rated
}
