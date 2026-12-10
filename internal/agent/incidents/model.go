// Package incidents is the Postgres incident memory: one row per investigated alert group, read by
// recall (what happened the last time), the resolve path, correlation and the dedup lookups. The
// table is shared with the TypeScript agent during a rollback, so every statement is the TS one
// (agent/incidents/index.ts) and a NULL cluster reads as the local cluster.
package incidents

import (
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
)

// topLevel is TOP_LEVEL: a child row (agent/correlation) shares its parent's thread_ts but is never
// itself a parent and never surfaces in recall. An unlinked child (stored while its parent's
// investigation was in flight) is known by its rca prefix, so both halves are needed.
const topLevel = TopLevel

// TopLevel is the predicate for readers outside this package (the digest's counts); a reader that
// aliases the table prefixes parent_id and rca itself.
const TopLevel = "parent_id IS NULL AND rca NOT LIKE 'Merged into%'"

// Scope is the multi-cluster predicate: only rows of Cluster, with a NULL row read as Local. A nil
// *Scope means single-cluster mode: no cluster predicate. A nil Cluster is an alert with no (or an
// unknown) cluster, which matches the rows that read as no cluster at all.
type Scope struct{ Cluster, Local *string }

// ScopeFor is the scope of an alert's labels (TS alertCluster + the registry's local), nil in
// single-cluster mode.
func ScopeFor(labels map[string]string, reg cluster.Registry) *Scope {
	c, applies := cluster.AlertCluster(labels, reg)
	if !applies {
		return nil
	}
	return &Scope{Cluster: nilIfEmpty(c), Local: nilIfEmpty(reg.Local)}
}

// ResolveScope is DevOpsAgent.alertScope: in strict mode the alert's cluster, or the local cluster
// for an unlabelled one (NULL reads as local, and that is what an unlabelled store wrote); nil in
// single-cluster mode.
func ResolveScope(labels map[string]string, reg cluster.Registry) *Scope {
	if !reg.Strict {
		return nil
	}
	c, _ := cluster.AlertCluster(labels, reg)
	local := nilIfEmpty(reg.Local)
	if cl := nilIfEmpty(c); cl != nil {
		return &Scope{Cluster: cl, Local: local}
	}
	return &Scope{Cluster: local, Local: local}
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Incident is one row to store (TS store()'s arguments). Its cluster is the alert's own, read off
// Labels through the registry (an unregistered label stores NULL), never passed in.
type Incident struct {
	Labels map[string]string // the label set the dedup claim was taken on
	RCA    string
	// Channel and ThreadTs link the Slack thread; both empty stores no link.
	Channel, ThreadTs string
	// AlertSeverity is the group-resolved Alertmanager severity the card rendered (nil: read the
	// label). Passed in, never written back into Labels: the dedup fingerprint covers every key.
	AlertSeverity  *string
	Changes        any        // the change timeline; nil stores NULL
	Subjects       []string   // the service-level identity; nil stores NULL
	Child          bool       // a merge into an open incident on the same thread
	AlertStartedAt *time.Time // the alert's own start (Alertmanager startsAt)
}

// ResolvedThread is what a resolve hands back: the thread to tell and what the message offers.
type ResolvedThread struct {
	ID               int64
	Channel          string
	ThreadTs         string
	AssessedSeverity string // "" = not assessed
	HasRootCause     bool
}

// OpenIncident is an open top-level incident, the candidates of the relatability check.
type OpenIncident struct {
	ID                                      int64
	Channel, ThreadTs, Alertname, Namespace string
	Subjects                                []string
	StartedAt                               int64 // ms: alert_started_at, else created_at
	Resolved                                bool
}

// OpenLabels is an open top-level incident with its group labels (correlation reads keys out of them).
type OpenLabels struct {
	ThreadTs, Channel, Alertname, Namespace string
	GroupLabels                             map[string]string
	StartedAt                               int64
}

// GroupIncident is the incident a group's labels match exactly (a flap, or a group still firing).
type GroupIncident struct {
	ID                int64
	Channel, ThreadTs string
	At                time.Time // resolved_at for RecentlyResolved, created_at for OpenForGroup
}

// AlertIdentity is the alert a Slack thread is anchored to.
type AlertIdentity struct{ Alertname, Namespace string }

// ResolvedIncident is what markResolvedById / reopenById hand back: the thread and the label set
// the dedup claim was taken under.
type ResolvedIncident struct {
	Channel, ThreadTs, Alertname string
	Namespace                    *string
	GroupLabels                  map[string]string
}

// UnresolvedIncident is a reconciler candidate.
type UnresolvedIncident struct {
	ID                int64
	Alertname         string
	Namespace         *string
	Channel, ThreadTs string
	GroupLabels       map[string]string // nil on rows stored before migration 007
	ClearedSeenAt     *time.Time
	Cluster           *string // NULL = the local cluster
}

// RecentResolved is a recently resolved incident that concluded something (recurrence candidates).
type RecentResolved struct {
	ID                    int64
	CreatedAt, ResolvedAt time.Time
	RootCause             string
	GroupLabels           map[string]string
	Subjects              []string
}

// Feedback is human-confirmed feedback (the trusted recall tier).
type Feedback struct {
	SlackUser, TriggerKey, RawExcerpt, Outcome string
	ConfirmedRootCause, ActionTaken            *string
}

// FeedbackResult is storeFeedback's verdict.
type FeedbackResult string

// The three outcomes of StoreFeedback.
const (
	FeedbackStored    FeedbackResult = "stored"
	FeedbackDuplicate FeedbackResult = "duplicate"
	FeedbackFailed    FeedbackResult = "failed"
)
