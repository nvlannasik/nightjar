package proposal

import (
	"bytes"
	_ "embed" // the static half of the proposal prompt
	"encoding/json"
	"strconv"
	"strings"

	"github.com/nvlannasik/nightjar/internal/agent/guards"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// ProposableActions is every action Parse accepts, and therefore every action the proposal prompt
// has to OFFER. The two drifted once (k8s_delete_orphan reached the parser and the MCP server but not
// the prompt, so the model chose from five actions, none the one it needed, and nothing errored).
// TestPromptOffersEveryParseableAction is what makes this list load-bearing.
var ProposableActions = []string{
	"k8s_rollout_restart",
	"k8s_set_image",
	"k8s_set_resources",
	"k8s_scale",
	"k8s_delete_pod",
	"k8s_delete_orphan",
	"k8s_rollout_undo",
	"k8s_cordon",
	"k8s_uncordon",
	"k8s_drain",
	"vm_restart_service",
}

// System is PROPOSAL_SYSTEM.
const System = "You propose Kubernetes remediation actions after an incident investigation. Output ONLY a JSON object, no prose."

// promptTail is everything buildProposalPrompt writes after the context: the numbered action list and
// its rules, byte for byte (go test compares the whole prompt to the TS output).
//
//go:embed prompt_tail.txt
var promptTail string

const (
	ctxMax  = 6000
	ctxHead = 4000
	ctxTail = 1500
)

// labelsJSON is JSON.stringify(labels): no HTML escaping, U+2028 raw. Go sorts the keys, and so does
// Alertmanager, which is where alert labels come from.
func labelsJSON(labels map[string]string) string {
	if labels == nil {
		labels = map[string]string{}
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(labels)
	return jsstr.RawLineSeps(strings.TrimSuffix(b.String(), "\n"))
}

// BuildPrompt is buildProposalPrompt. The context is the RCA without its Runbook, head+tail when long:
// the concrete fix sits in Recommended Actions at the END, and a head-only slice cut it off.
func BuildPrompt(labels map[string]string, full string) string {
	rca := guards.WithoutRunbook(full)
	ctx := rca
	if jsstr.Len16(rca) > ctxMax {
		ctx = jsstr.Cut16(rca, ctxHead) + "\n...[truncated]...\n" + jsstr.Tail16(rca, ctxTail)
	}
	return "An investigation just completed (alert-driven RCA, or a direct user request in Slack).\nAlert labels: " +
		labelsJSON(labels) + "\n\nContext:\n" + ctx + "\n\n" + promptTail
}

const timelineMax = 1200

// capTimeline keeps whole lines, in order (the alerting workload's entries come first), so the RCA's
// middle never falls into the gap between the head and tail the prompt keeps.
func capTimeline(timeline string) string {
	if jsstr.Len16(timeline) <= timelineMax {
		return timeline
	}
	lines := strings.Split(timeline, "\n")
	kept, n := 0, -1
	for kept < len(lines) && n+1+jsstr.Len16(lines[kept]) <= timelineMax {
		n += 1 + jsstr.Len16(lines[kept])
		kept++
	}
	return strings.Join(lines[:kept], "\n") + "\n… (+" + strconv.Itoa(len(lines)-kept) + " more lines)"
}

// MemoryMax is the cap TS's caller (app/alerts.ts) puts on the recall block before AlertContext.
const MemoryMax = 1600

// CapMemory is `memory.slice(0, 1600)`, the caller's cut. A pair JS would split is dropped whole.
func CapMemory(memory string) string { return jsstr.Cut16(memory, MemoryMax) }

// AlertContext is buildAlertProposalContext: the change timeline first (the revision numbers a rollback
// needs live there and nowhere else), then incident/remediation memory, then the RCA.
func AlertContext(timeline, memory, rca string) string {
	var head []string
	for _, s := range []string{capTimeline(timeline), memory} {
		if s != "" {
			head = append(head, s)
		}
	}
	if len(head) == 0 {
		return rca
	}
	return strings.Join(head, "\n\n") + "\n\n---\n\n" + rca
}

// previousTurnChars bounds the previous turn the proposal sees: BuildPrompt keeps the TAIL of what it is
// given (Recommended Actions live there), so an unbounded history would push this turn out of the window.
const previousTurnChars = 1500

// MentionContext is buildProposalContext (app/mention.ts): what the proposal call is asked to act on after
// a mention, this turn plus the turn that set it up. An approval turn is two sentences long ("ya", and an
// offer) while everything that justifies the action was said the turn before.
func MentionContext(userText, reply, offer, previousReply string) string {
	prior := ""
	if p := jsstr.Trim(previousReply); p != "" {
		prior = "Previous turn — the agent's own findings, which this request is answering:\n" + jsstr.Truncate(p, previousTurnChars) + "\n\n"
	}
	out := prior + "User request: " + userText + "\n\nAgent reply:\n" + reply
	if offer != "" {
		out += "\n\nAgent offered: " + offer
	}
	return out
}
