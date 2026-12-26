package remediation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
	"github.com/nvlannasik/nightjar/pkg/safe"
)

// ApplyWatch is what an opened GitOps PR leaves for the apply-watch: the workload, and what it should
// end up running.
type ApplyWatch struct {
	Target Target           `json:"target"`
	Expect ApplyExpectation `json:"expect"`
}

// ExecResult is how an approval click ended (TS executeRemediation's return).
type ExecResult struct {
	// Text is the card's new text and the thread note.
	Text string
	// Target is the workload to schedule the pod-readiness check on (ScheduleCheck); nil = none.
	Target *Target
	// AwaitApply is a GitOps PR's watch (ScheduleAwaiting); nil = none.
	AwaitApply *ApplyWatch
	// BackupJSON is the deleted orphan's manifest (already on the row), indented in the tool's own key
	// order for the thread (BackupText). Empty for any other action.
	BackupJSON string
	// Cluster is the row's cluster name in multi-cluster mode, "" otherwise: schedule on it.
	Cluster string
}

// noPodTarget: actions whose result leaves no pods to measure, so no readiness check is scheduled.
var noPodTarget = map[string]bool{"k8s_delete_orphan": true, "k8s_cordon": true, "k8s_uncordon": true, "k8s_drain": true, "vm_restart_service": true}

const (
	textNotFound = "⚠️ Remediation not found (or the store is unavailable)."
	textExpired  = "⌛ This approval window (15 min) has passed — re-run the investigation for a fresh proposal."
	textTaken    = "⚠️ This remediation was already handled by another approver or process."
)

func (r *Remediator) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Remediator) verifyDelay() time.Duration {
	if r.VerifyDelay > 0 {
		return r.VerifyDelay
	}
	return 300 * time.Second
}

func (r *Remediator) strict() bool { return r.Clusters != nil && r.Clusters.Strict }

// onCluster runs on a stored cluster (NULL = the local one) in multi-cluster mode; as-is otherwise.
func (r *Remediator) onCluster(ctx context.Context, stored string) context.Context {
	if !r.strict() {
		return ctx
	}
	name := cluster.StoredCluster(stored, *r.Clusters)
	if name == "" {
		return cluster.WithCluster(ctx, nil)
	}
	return cluster.WithCluster(ctx, &name)
}

// cleanup is the ctx for what must land after the click's own ctx is gone: recording the outcome.
func cleanup(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

// RefusalText is what a claim that did not win says (a click's card; the dashboard's late decision).
func RefusalText(k ClaimKind) string {
	switch k {
	case ClaimExpired:
		return textExpired
	case ClaimTaken:
		return textTaken
	}
	return textNotFound
}

// cleanupTimeout bounds recording an outcome (a var so a test can shrink it).
var cleanupTimeout = 15 * time.Second

// toolTimeout is Deps.ToolTimeout, else pkg/mcpclient's default (MCP_TOOL_TIMEOUT_SECONDS, 45 s).
func (r *Remediator) toolTimeout() time.Duration {
	if r.ToolTimeout > 0 {
		return r.ToolTimeout
	}
	return 45 * time.Second
}

// Claim is the atomic half of an approval: proposed -> executing in one statement, bounded by the window. A
// caller that has to answer before the write runs claims, answers, and then Runs a won claim; nothing else
// may run one. The error is only a failed claim.
func (r *Remediator) Claim(ctx context.Context, id int64, approvedBy string) (ClaimResult, error) {
	// On the cleanup ctx: a drain landing mid-UPDATE must not leave a committed `executing` row unacted on.
	cctx, cancel := cleanup(ctx)
	defer cancel()
	return r.Store.ClaimForExecution(cctx, id, approvedBy)
}

// Execute is the approve path of a click: Claim, then Run. Every execution failure is a failed ExecResult
// text; the error is only a failed claim.
func (r *Remediator) Execute(ctx context.Context, id int64, approvedBy string) (ExecResult, error) {
	claim, err := r.Claim(ctx, id, approvedBy)
	if err != nil {
		return ExecResult{}, err
	}
	if claim.Kind != ClaimWon {
		return ExecResult{Text: RefusalText(claim.Kind)}, nil
	}
	return r.Run(ctx, id, approvedBy, claim), nil
}

// Run replays the stored action of a claim this caller WON, on the row's cluster, and records the outcome.
// A panic is recovered into a failed row: it must not stay `executing`.
func (r *Remediator) Run(ctx context.Context, id int64, approvedBy string, claim ClaimResult) ExecResult {
	if claim.Kind != ClaimWon { // a claim somebody else won, or none, is not a licence to write
		return ExecResult{Text: RefusalText(claim.Kind)}
	}
	ctx = r.onCluster(ctx, claim.Cluster)
	var out ExecResult
	if err := safe.Call(ctx, "remediation execute", func() error {
		out = r.executeClaim(ctx, id, approvedBy, claim)
		return nil
	}); err != nil {
		// A panic after the claim: the row must not stay `executing` for ever.
		cctx, cancel := cleanup(ctx)
		defer cancel()
		r.Store.Finish(cctx, id, false, err.Error())
		return ExecResult{Text: "❌ *Remediation failed* — " + claim.Action + ": " + jsstr.Truncate(err.Error(), 300)}
	}
	if r.strict() {
		out.Cluster = cluster.StoredCluster(claim.Cluster, *r.Clusters)
	}
	return out
}

func (r *Remediator) executeClaim(ctx context.Context, id int64, approvedBy string, claim ClaimResult) ExecResult {
	if g, _ := claim.Params["gitops"].(bool); g {
		return r.executeGitOps(ctx, id, approvedBy, claim.Params)
	}
	// stored params = tool input + display fields; strip the display fields before the call
	args := map[string]any{}
	for k, v := range claim.Params {
		if k != "reason" && k != "summary" {
			args[k] = v
		}
	}
	label := claim.Action
	if s, ok := claim.Params["summary"].(string); ok {
		label = s
	}
	if claim.Action == "vm_restart_service" {
		// A VM restart is queued, not run: the id is how the VM's report finds this card's thread.
		args["remediation_id"] = float64(id)
	}
	// Once approved the write is not the turn's to cancel: a drain mid-call would record "failed" for a
	// write the server may already have applied. It is bounded like any tool call instead.
	// Created before the MCP client's own timeout of the same length, so this one expires first and the
	// client never retries a write.
	actx, stop := context.WithTimeout(context.WithoutCancel(ctx), r.toolTimeout())
	result, err := r.Tools.CallTool(actx, claim.Action, args)
	stop()
	// AFTER the call: the recording gets its full budget however long the call took.
	cctx, cancel := cleanup(ctx)
	defer cancel()
	if err != nil && errors.Is(actx.Err(), context.DeadlineExceeded) {
		// The call's own limit ended it: the server may have applied the change. The row stays `failed` (the
		// column's values are a contract), what is stored and said is what is known.
		known := fmt.Sprintf("No answer within %d seconds. The change may have been applied: check it in the cluster before trying again.", int(math.Ceil(r.toolTimeout().Seconds())))
		r.Store.Finish(cctx, id, false, OutcomeUnknown+strings.ToLower(known[:1])+known[1:]) // the sweeper's prefix
		return ExecResult{Text: fmt.Sprintf("⚠️ *Remediation not confirmed* — %s: %s", label, known)}
	}
	if err != nil {
		r.Store.Finish(cctx, id, false, err.Error())
		return ExecResult{Text: fmt.Sprintf("❌ *Remediation failed* — %s: %s", label, jsstr.Truncate(err.Error(), 300))}
	}
	ok := !strings.HasPrefix(result, "Error:")
	// BEFORE Finish: Finish cuts `result` to 2000 chars, and the manifest is the undo for the one
	// action that cannot be undone from the cluster. A parse failure never fails a successful delete.
	var backup map[string]any
	if ok && claim.Action == "k8s_delete_orphan" {
		if m, found := gates.BackupFrom(result); found {
			backup = m
			r.Store.SaveBackup(cctx, id, m)
		}
	}
	r.Store.Finish(cctx, id, ok, result)
	if !ok {
		return ExecResult{Text: fmt.Sprintf("❌ *Remediation failed* — %s:\n`%s`", label, jsstr.Truncate(result, 400))}
	}
	out := ExecResult{Text: fmt.Sprintf("✅ *Remediation executed* — %s (approved by %s)\n`%s`", label, Mention(approvedBy), jsstr.Truncate(result, 400))}
	if backup != nil {
		out.BackupJSON = indentedBackup(result)
	}
	if !noPodTarget[claim.Action] {
		out.Target = &Target{Namespace: jsOr(args["namespace"], ""), Name: targetName(args)}
	}
	return out
}

var podSuffix = regexp.MustCompile(`-[a-z0-9]+$`)

// targetName: delete_pod targets a pod, not a workload; the random suffix goes so verification matches
// the REPLACEMENT pod.
func targetName(args map[string]any) string {
	if n, ok := args["name"]; ok && n != nil {
		return jsString(n)
	}
	return podSuffix.ReplaceAllString(jsOr(args["pod"], ""), "")
}

// jsOr is String(v ?? def).
func jsOr(v any, def string) string {
	if v == nil {
		return def
	}
	return jsString(v)
}

// indentedBackup is the manifest as JSON.stringify(m, null, 2) prints it, in the tool's own key order.
// shortcut: numbers and \u escapes keep their source spelling (JS re-prints them); fine for k8s manifests.
func indentedBackup(result string) string {
	var top struct {
		M json.RawMessage `json:"backupManifest"`
	}
	var buf bytes.Buffer
	if json.Unmarshal([]byte(result), &top) != nil || json.Indent(&buf, top.M, "", "  ") != nil {
		return ""
	}
	return buf.String()
}

// BackupText is the thread post for a deleted object's manifest (before Slack's splitting).
func BackupText(id int64, manifestJSON string) string {
	return fmt.Sprintf("♻️ *Backup of the deleted object* — remediation `%d`. Restore with `kubectl apply -f -` and this manifest:\n```\n%s\n```", id, manifestJSON)
}

// ProgressText is the card while the action runs.
func ProgressText(id int64, user string) string {
	return fmt.Sprintf("⏳ Executing remediation %d — approved by %s...", id, Mention(user))
}

// Reject closes a still-proposed card.
func (r *Remediator) Reject(ctx context.Context, id int64, by string) (string, error) {
	text, _, err := r.Decline(ctx, id, by)
	return text, err
}

// Lapsed is Store.Lapsed: whether a refused row was closed by the passing of its window.
func (r *Remediator) Lapsed(ctx context.Context, id int64) (bool, error) {
	return r.Store.Lapsed(ctx, id)
}

// Decline is Reject that also says how it ended: ClaimWon flipped, ClaimTaken somebody was first (or it
// expired), ClaimNone no such row. The text is Reject's.
func (r *Remediator) Decline(ctx context.Context, id int64, by string) (string, ClaimKind, error) {
	k, err := r.Store.Decline(ctx, id, by)
	if err != nil {
		return "", k, err
	}
	if k == ClaimWon {
		return fmt.Sprintf("🚫 Remediation rejected by %s. Nothing was executed.", Mention(by)), k, nil
	}
	return "⚠️ Already handled (or expired).", k, nil
}
