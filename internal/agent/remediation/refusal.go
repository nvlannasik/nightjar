package remediation

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/rcatext"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/proposal"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/pkg/logger"
)

// RefusalContext is what the chain needs beside the proposal. Thread is the Slack thread whose tool
// output is the evidence ("" = no conversation: the grounding gates then fail as TS does).
type RefusalContext struct {
	UserRequested bool
	Thread, Offer string
	Labels        map[string]string
	RCA           string
}

// RefusalFor is every gate that can refuse a proposal before the dry-run, in production's order: ONE
// chain, called by proposeRemediation and by replay alike (TS Remediator.refusalFor). The gate names are
// the words the log has always used. The duplicate-card check, the dry-run and the stale-rollback check
// stay outside: one is a fact about the store, the others about the live cluster. It records nothing;
// the caller records the refusal it acts on (RecordRefusal), as TS does.
func (r *Remediator) RefusalFor(ctx context.Context, p gates.Proposal, rc RefusalContext) *proposal.Refusal {
	refuse := func(gate, reason string) *proposal.Refusal {
		if reason == "" {
			return nil
		}
		return &proposal.Refusal{Gate: gate, Reason: reason}
	}
	// First, and for a user's request too: every check below that reads the spec reads it by kind, and a
	// wrong kind makes each of them fail open (bench B04).
	if f := refuse("kind gate", r.kindRefusalFor(ctx, p)); f != nil {
		return f
	}
	evidence := r.threadEvidence(ctx, rc.Thread)
	if f := refuse("node gate", r.nodeRefusalFor(ctx, p, rc.UserRequested)); f != nil {
		return f
	}
	// Skipped for a user request: the guard stops the MODEL reaching for a gesture when it cannot place
	// a fault; a person who asks has placed it themselves.
	if !rc.UserRequested {
		if f := refuse("replacement guard", r.replacementOrRBAC(ctx, p, mentions(rc), evidence)); f != nil {
			return f
		}
	}
	// Quarantine, orphan and rollback are NOT skipped for a user request: asking is not evidence.
	if f := refuse("quarantine gate", gates.QuarantineRefusal(p, evidence)); f != nil {
		return f
	}
	if f := refuse("orphan gate", gates.OrphanDeleteRefusal(p, evidence)); f != nil {
		return f
	}
	if p.Action == "k8s_rollout_undo" {
		if f := refuse("rollback gate", gates.RollbackRefusal(p, r.Timeline(ctx, rc.Thread))); f != nil {
			return f
		}
	}
	if f := refuse("offer gate", gates.OfferMismatchRefusal(p, rc.Offer)); f != nil {
		return f
	}
	if f := refuse("target gate", gates.UngroundedTargetRefusal(p, evidence, rc.Labels)); f != nil {
		return f
	}
	if !rc.UserRequested {
		if f := refuse("resource-fault gate", gates.ResourceFaultRefusal(p, evidence)); f != nil {
			return f
		}
		if f := refuse("scale gate", gates.ScaleOutRefusal(p, evidence)); f != nil {
			return f
		}
	}
	return refuse("image gate", r.imageRefusalFor(ctx, p, rc.Thread, rc.RCA))
}

// RecordRefusal is the one trace line a refusal gets (TS records it in proposeRemediation's callback):
// the gate event `remediation-<gate>`, outcome "refused", the reason as detail, and TS's log line.
func (r *Remediator) RecordRefusal(ctx context.Context, thread string, p gates.Proposal, f *proposal.Refusal) {
	logger.FromContext(ctx).Info("[remediation] " + f.Gate + " refused " + p.Summary + ": " + f.Reason)
	r.Trace.Gate(ctx, thread, trace.RefusalGate(f.Gate), "refused", f.Reason, nil)
}

// mentions is what may name the target as the fault: the Root Cause (never the Immediate line, where
// the reflex restart is written; the whole text when there is no section) and the alert's labels as
// key=value, so `service=api` reads as the Service, never as the Deployment `api`.
func mentions(rc RefusalContext) string {
	root := rcatext.Section(rc.RCA, "Root Cause")
	if root == "" {
		root = rc.RCA
	}
	keys := make([]string, 0, len(rc.Labels))
	for k := range rc.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]string, len(keys))
	for i, k := range keys {
		pairs[i] = fmt.Sprintf("%s=%s", k, rc.Labels[k])
	}
	return root + "\n" + strings.Join(pairs, " ")
}
