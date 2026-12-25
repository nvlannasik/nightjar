// Package slackapp is the Slack app (TS app/{index,mention,commands,feedback}.ts): the socket-mode
// handler that turns an app_mention, a reaction and a button press into the mention flow, the
// commands (status, digest, postmortem, learn), the feedback buttons and the allowlist. It sits
// above internal/agent/intake (it needs the Worker's reply post-processing) and internal/agent/slack
// (the thread queue and the drain), which is why it is not in the latter.
package slackapp

import (
	"context"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/agent/postmortem"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// Investigator is *loop.Investigator.
type Investigator interface {
	Investigate(ctx context.Context, thread, message string, o loop.InvestigateOptions) (string, error)
	ThreadCluster(ctx context.Context, thread string) string
}

// Replier is the reply post-processing the alert path and the mention path share: *intake.Worker.
type Replier interface {
	ConversationReply(ctx context.Context, reply, thread string, reformat bool) string
	WarnIfUngrounded(ctx context.Context, channel, thread, answer, trigger string)
	NotifyIfLowConfidence(ctx context.Context, channel, thread, rca string)
}

// Memory is the conversation memory the mention path reads and writes: *memory.Conversation. Callers
// serialise per thread (the ThreadQueue does).
type Memory interface {
	Get(ctx context.Context, thread string) ([]wire.Message, error)
	Append(ctx context.Context, thread string, m wire.Message) error
	SetCluster(ctx context.Context, thread, cluster string) error
	GetVm(ctx context.Context, thread string) (string, error)
	SetVm(ctx context.Context, thread, host string) error
	MarkRcaSent(ctx context.Context, thread string) error
	// SetChannel notes the channel a thread lives in: what a question from outside Slack answers in.
	SetChannel(ctx context.Context, thread, channel string) error
}

// Incidents is the incident store's side of the app: *incidents.Store.
type Incidents interface {
	ThreadAlertIdentity(ctx context.Context, channel, threadTs string) (*incidents.AlertIdentity, error)
	FindIncidentByThread(ctx context.Context, channel, threadTs string) (int64, error)
	RootCauseOf(ctx context.Context, id int64) (alertname, rootCause string, found bool, err error)
	StoreFeedback(ctx context.Context, id int64, fb incidents.Feedback) (incidents.FeedbackResult, error)
}

// Statuses is on-call's word on an incident: *incidents.IncidentLifecycle.
type Statuses interface {
	SetStatus(ctx context.Context, channel, threadTs, by string, cmd incidents.StatusCommand) (incidents.StatusReply, error)
}

// DedupClearer releases an alert's claim: *alerts.Dedup.
type DedupClearer interface {
	Clear(ctx context.Context, labels map[string]string)
}

// Learner is `@agent learn`: *feedback.Learner.
type Learner interface {
	Learn(ctx context.Context, channel, threadTs, triggerUser, triggerTs, transcript, humanText string) (string, error)
}

// Postmortems is the postmortem rows and the facts a draft is built from: *postmortem.Store.
type Postmortems interface {
	Facts(ctx context.Context, incidentID int64) (*postmortem.Facts, error)
	Exists(ctx context.Context, incidentID int64) bool
	Store(ctx context.Context, incidentID int64, requestedBy, markdown, backend string) (int64, error)
}

// Drafter makes the one model call a postmortem costs: *postmortem.Drafter.
type Drafter interface {
	Draft(ctx context.Context, f postmortem.Facts, thread string) (markdown, backend string, err error)
}

// VMStore is the registered VM agents (3f's); nil Deps.VMs means none are configured and no mention
// ever binds a VM.
type VMStore interface {
	// Hosts are the live registered VMs.
	Hosts(ctx context.Context) ([]loop.VMTarget, error)
	// Registered is one host, nil when it is not registered.
	Registered(ctx context.Context, host string) (*loop.VMTarget, error)
}

// Tours is the cluster tour's data (TS agent.tourNamespace / clusterModel); nil means no tours.
type Tours struct {
	// Namespace is the namespace a tour mention names (matched against the live list), "" for none.
	// It reads under the ctx's cluster.
	Namespace func(ctx context.Context, text string) string
	// Model is the cluster's model for a namespace scope, nil when it could not be built. It may wait
	// on a cold build; the caller bounds it (ModelWait).
	Model func(ctx context.Context, cluster, ns string) *onboarding.ClusterModel
	// LastInventory is the thread's latest k8s_cluster_inventory result, "" for none.
	LastInventory func(ctx context.Context, thread string) string
	// ModelWait bounds the prefetch (TS 20 s): past it the tour goes on without the model.
	ModelWait time.Duration
}

// MentionProposal is what the proposal step reads after a mention's reply (TS proposeAfterMention).
// 3e implements the gate and the card; until then Deps.Proposer is nil and nothing happens.
type MentionProposal struct {
	Channel, ThreadTs string
	UserText          string // the mention without the @agent
	Reply             string // as posted
	IsRCA             bool
	PreviousReply     string // the agent's last words before this turn
	Offer             string // the thread's last assistant text AFTER the turn: it still carries the [OFFER] line the reply lost
}

// Proposer is guarded remediation's mention-side entry (3e).
type Proposer interface {
	ProposeAfterMention(ctx context.Context, p MentionProposal)
}
