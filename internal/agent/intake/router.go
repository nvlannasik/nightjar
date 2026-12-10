// Package intake is alert intake and routing (TS app/alerts.ts, minus the investigation itself): the
// Alertmanager webhook, and the decision for each firing group — join a running investigation,
// continue an open incident, reopen a flap, correlate into a related incident, or investigate —
// plus resolve handling. It lives beside internal/agent/alerts, not in it, because incidents and
// correlation import alerts.
//
// Several replicas receive the same Alertmanager groups. The dedup claim is the one atomic step
// (alerts.Dedup, SET NX); a resolve that beats the incident row is held per group (Unstored) and
// handed to the investigating replica through the inflight: mirror when it is not this one.
package intake

import (
	"context"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/correlation"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// Job is an alert investigation to run: the TS ResumeJob, which is also what a shutdown keeps.
type Job = alerts.ResumeJob

// Investigator starts the investigation of a routed group (Task 12 implements it).
//
// Investigate registers nothing: the router has already called Register. It must return once the
// work is queued on the thread (ThreadQueue.Run, tracked with its resume job, semaphore inside),
// never when it is done. The ctx it receives carries values only: routing ends, and its ctx with
// it, long before the investigation does. The queued goroutine builds its own turn ctx:
//
//	turn, stop := r.TurnCtx(ctx) // cancelled at the END of the shutdown drain
//	defer stop()
//
// runs the turn on it (ThreadQueue.Run) and applies slack.TurnCut(turn, err) to what it returns
// (a cut turn posts no error of its own; the drain's notice or resume job is the thread's one
// message).
//
// The queued turn must defer Finish on EVERY exit (success, failure, cut), with a closure so that
// `stored` is read when the turn ends, not when the defer runs:
//
//	defer func() { r.Finish(ctx, threadTs, labels, stored) }()
//
// A local Unstored entry has no TTL, and one left behind makes every later firing of the group join
// a thread nobody answers.
type Investigator interface {
	Investigate(ctx context.Context, job Job)
}

// Followup asks the capped conversation-mode question a merged alert puts to its parent's thread:
// the light route, MENTION_TOOL_ROUNDS, the reply post-processed and posted into the thread. An
// error is logged only; the thread already has the merge line.
type Followup interface {
	Answer(ctx context.Context, channel, threadTs, question string) error
}

// Tracker is the shutdown drain's view (slack.InFlightWork[Accepted] through WorkTracker): Ctx is
// the context every tracked turn must run on, cancelled at the END of the drain budget; Track
// registers work the drain must wait for and name, and returns its done. A nil Tracker means no
// drain: turns run on a context that ignores the request's cancellation and nothing is tracked.
type Tracker interface {
	Ctx() context.Context
	Track(channel, threadTs, kind string) (done func())
}

// Store is the incident memory the router reads and writes (incidents.Store satisfies it).
type Store interface {
	ResolveIncident(ctx context.Context, labels map[string]string) (*incidents.ResolvedThread, error)
	RecentlyResolved(ctx context.Context, labels map[string]string, withinMinutes int) (*incidents.GroupIncident, error)
	ReopenByID(ctx context.Context, id int64, by string) (*incidents.ResolvedIncident, error)
	OpenForGroup(ctx context.Context, labels map[string]string, maxHours int) (*incidents.GroupIncident, error)
	OpenRelatable(ctx context.Context, namespace string, sinceMinutes int, scope *incidents.Scope) ([]incidents.OpenIncident, error)
	OpenWithLabels(ctx context.Context, sinceMinutes int, scope *incidents.Scope) ([]incidents.OpenLabels, error)
	Store(ctx context.Context, in incidents.Incident) (int64, error)
}

// Deps is everything a Router needs; Poster, Dedup, InFlight, Store, Tools, Queue and Investigator
// are required.
type Deps struct {
	Channel  string // SLACK_ALERT_CHANNEL; "" skips every alert
	Token    string // ALERT_WEBHOOK_TOKEN; "" leaves /alert open (as TS, with a warning)
	Reg      cluster.Registry
	Poster   slackx.Poster
	Dedup    *alerts.Dedup
	InFlight *alerts.InFlight
	Store    Store
	Tools    mcpclient.Tools     // the cluster-routing MCP client: Alertmanager, k8s_list_pods, the call graph
	Graphs   *correlation.Graphs // nil: no call-graph correlation
	Queue    *slack.ThreadQueue
	Sem      *slack.Semaphore
	Track    Tracker

	Investigator Investigator
	Followup     Followup
	// DelegationHint is subagent.DelegationHint with the config bound; nil = "".
	DelegationHint func(*correlation.Subjects) string
	// Postmortem posts the automatic draft of a resolved severe incident (D2); nil = off.
	Postmortem     func(ctx context.Context, channel, threadTs string, incidentID int64, severity string)
	AutoSeverities []string // POSTMORTEM_AUTO_SEVERITIES
	LearnReaction  string   // SLACK_LEARN_REACTION; "" = white_check_mark
	Now            func() time.Time
}

// Router routes alert groups. Build with New.
type Router struct {
	Deps
	unstored *Unstored
	bg       sync.WaitGroup

	mu        sync.Mutex
	followUps map[string]time.Time // parent thread -> last subject-merge follow-up (this replica)
}

// New returns a Router; it never starts anything.
func New(d Deps) *Router {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.LearnReaction == "" {
		d.LearnReaction = "white_check_mark"
	}
	return &Router{Deps: d, unstored: NewUnstored(), followUps: map[string]time.Time{}}
}

// Unstored is this replica's alert investigations whose incident row is not stored yet.
func (r *Router) Unstored() *Unstored { return r.unstored }

// Wait blocks until the background posts (postmortem drafts) are done: shutdown and tests.
func (r *Router) Wait() { r.bg.Wait() }

// Register records a running investigation: this replica's Unstored and its inflight: mirror, so
// another replica can correlate against it and hand it a resolve. A held resolve never travels with
// a job: a resumed run asked Alertmanager just now. Task 12 calls it for a resumed job too.
func (r *Router) Register(ctx context.Context, job Job) {
	running := job.Running
	running.Resolved = nil
	r.unstored.Set(job.ThreadTs, running)
	r.InFlight.Publish(ctx, job.ThreadTs, running)
}

// Unregister forgets an investigation: its Unstored entry and its inflight: mirror. Task 12 calls
// Finish, which ends in this.
func (r *Router) Unregister(ctx context.Context, threadTs string) {
	r.unstored.Delete(threadTs)
	r.InFlight.Remove(context.WithoutCancel(ctx), threadTs)
}

// Finish ends an alert investigation on EVERY exit (defer it): when its incident was stored it
// first closes the incident if a resolve was held for it, then it always unregisters. TS does the
// same in a `finally`, and the drain does it for a cut one (Forget).
func (r *Router) Finish(ctx context.Context, threadTs string, labels map[string]string, stored bool) {
	ctx = context.WithoutCancel(ctx) // a cut turn's ctx is done; the cleanup is not
	if stored {
		r.CloseIfResolvedEarly(ctx, threadTs, labels)
	}
	r.Unregister(ctx, threadTs)
}

// Forget drops this replica's own record of a cut alert: wire it as slack.CutNotifier.Forget (the
// notifier removes the inflight: entry itself).
func (r *Router) Forget(threadTs string) { r.unstored.Delete(threadTs) }

// TurnCtx is ctx's values on the drain's cancellation: a turn (an investigation, a follow-up, a
// postmortem draft) must outlive the request and the routing that started it, but not the
// shutdown. Call stop when the turn is over.
func (r *Router) TurnCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	c, cancel := context.WithCancel(context.WithoutCancel(ctx))
	if r.Track == nil {
		return c, cancel
	}
	stop := context.AfterFunc(r.Track.Ctx(), cancel)
	return c, func() { stop(); cancel() }
}

// IncidentKey is what a resolve matches an in-flight investigation on: alertname + namespace, plus
// the cluster label when the group has one (a stg resolve must never close a dev incident of the
// same alertname+namespace). No cluster label keeps the key without the suffix.
func IncidentKey(labels map[string]string) string {
	k := labels["alertname"] + "\x00" + labels["namespace"]
	if c := labels["cluster"]; c != "" {
		k += "\x00" + c
	}
	return k
}
