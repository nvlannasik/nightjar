package api

import (
	"context"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/digest"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/overview"
	"github.com/nvlannasik/nightjar/internal/agent/people"
	"github.com/nvlannasik/nightjar/internal/agent/postmortem"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/approval"
	"github.com/nvlannasik/nightjar/internal/agent/slackapp"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	"github.com/nvlannasik/nightjar/internal/agent/users"
)

// UserStore is the method set of *users.Store; tests pass fakes.
type UserStore interface {
	Count(ctx context.Context) (int, error)
	ActiveAdmins(ctx context.Context) (int, error)
	Create(ctx context.Context, nu users.NewUser) (users.User, error)
	ByUsername(ctx context.Context, name string) (users.User, bool, error)
	ByID(ctx context.Context, id int64) (users.User, bool, error)
	List(ctx context.Context) ([]users.User, error)
	Update(ctx context.Context, id int64, p users.Patch) (users.User, error)
	SetPassword(ctx context.Context, id int64, hash string) error
	SetPasswordAndRevoke(ctx context.Context, id int64, hash, keepToken string) error
	TouchLogin(ctx context.Context, id int64) error
}

// IncidentReader is the method set of *incidents.Store the dashboard reads.
type IncidentReader interface {
	List(ctx context.Context, f incidents.Filter) (incidents.Page, error)
	CountOpen(ctx context.Context) (n int, capped bool, err error)
	Detail(ctx context.Context, id int64) (*incidents.Detail, error)
	Children(ctx context.Context, parentID int64) ([]incidents.Child, error)
	FeedbackOf(ctx context.Context, incidentID int64) ([]incidents.FeedbackRow, error)
	MemoryKeys(ctx context.Context, f incidents.KeyFilter) (incidents.KeyPage, error)
	MemoryKey(ctx context.Context, alertname string, namespace *string) (incidents.KeyDetail, error)
	ThreadIncidents(ctx context.Context, threads []string) (map[string]incidents.ThreadIncident, error)
	ThreadChannel(ctx context.Context, thread string) (string, error)
	ReplayCandidates(ctx context.Context, days int) ([]incidents.ReplayCandidate, error)
}

// RecallReader is the text the agent's own recall puts in front of the model for an alert's labels: the
// incident memory's and the remediation memory's, each as the investigation reads it. A recall that could not
// be read is its error, never an empty text.
type RecallReader func(ctx context.Context, labels map[string]string) (incidents, remediations string, err error)

// ConversationReader is the method set of *memory.Conversation the dashboard reads. The app hands a reader that
// looks the agent's own store up when asked, so the API does not depend on when that store is built.
type ConversationReader interface {
	List(ctx context.Context, limit int) ([]memory.ThreadSummary, error)
	Inspect(ctx context.Context, thread string) (*memory.ThreadMemory, error)
	GetChannel(ctx context.Context, thread string) (string, error)
	InProcess() bool
}

// RemediationReader, UsageReader, TraceReader, PostmortemReader and NameLookup are what one incident's page
// reads from the stores that own the other tables.
type RemediationReader interface {
	ForIncident(ctx context.Context, incidentID int64) ([]remediation.Record, error)
}

type UsageReader interface {
	ForIncident(ctx context.Context, incidentID int64, threadTs string) ([]usage.Line, error)
}

type TraceReader interface {
	Timeline(ctx context.Context, threadTs string) ([]trace.Event, error)
	OtelTraceID(ctx context.Context, threadTs string) (string, error)
	Harness(ctx context.Context) (trace.Harness, error)
	Gate(ctx context.Context, name string) (trace.GateDrill, error)
	Export(ctx context.Context, threadTs string) ([]trace.Stored, error)
}

type PostmortemReader interface {
	HasDraft(ctx context.Context, incidentID int64) (bool, error)
	Latest(ctx context.Context, incidentID int64) (*postmortem.Draft, error)
	List(ctx context.Context) ([]postmortem.Summary, error)
}

// OverviewReader is *overview.Store; DigestReader is the archive of *digest.Store.
type OverviewReader interface {
	Load(ctx context.Context, r overview.Range, loc *time.Location) (overview.Overview, error)
}

type DigestReader interface {
	Archive(ctx context.Context) ([]digest.Entry, error)
}

// NameLookup answers a Slack id's name; an id it cannot name is absent.
type NameLookup interface {
	Names(ctx context.Context, ids []string) map[string]string
}

// ProfileLookup is what Slack says about ids (people.Directory): their profiles, and the first error code.
type ProfileLookup interface {
	Profiles(ctx context.Context, ids []string) (map[string]people.Profile, string)
}

// DecisionReader is the last 30 days of approve and reject clicks per person.
type DecisionReader interface {
	DecisionsByUser(ctx context.Context) ([]remediation.Decisions, error)
}

// FixDecider is what decides about a proposed fix from the dashboard: approval.Flow, through the claim a click in
// Slack takes. by is remediation.DashboardUser's.
type FixDecider interface {
	Decide(ctx context.Context, id int64, by string, approve bool) (approval.Decision, error)
}

// ThreadAsker is what takes a question from the dashboard into a Slack thread: *slackapp.App. by is
// remediation.DashboardUser's. AskRetryAfter is when a Throttled person may ask again.
type ThreadAsker interface {
	Ask(ctx context.Context, channel, thread, by, text string) (slackapp.Asked, error)
	AskRetryAfter(by string) time.Duration
	Answering(thread string) bool
}

// SessionStore is the method set of *users.Sessions.
type SessionStore interface {
	Create(ctx context.Context, userID int64, ua, ip string, now time.Time) (token, csrf string, err error)
	Lookup(ctx context.Context, token string, now time.Time) (users.Session, users.User, bool, error)
	Delete(ctx context.Context, token string) error
	DeleteForUser(ctx context.Context, userID int64) error
	Prune(ctx context.Context, now time.Time) (int64, error)
}

// Throttle is *users.Throttle without ClearUser, which only the users command needs.
type Throttle interface {
	Wait(ctx context.Context, username, ip string, now time.Time) (time.Duration, error)
	Fail(ctx context.Context, username, ip string, now time.Time) error
	Succeed(ctx context.Context, username, ip string) error
	Prune(ctx context.Context, olderThan time.Time) (int64, error)
}

var (
	_ UserStore          = (*users.Store)(nil)
	_ IncidentReader     = (*incidents.Store)(nil)
	_ RemediationReader  = (*remediation.Store)(nil)
	_ UsageReader        = (*usage.Store)(nil)
	_ TraceReader        = (*trace.Store)(nil)
	_ PostmortemReader   = (*postmortem.Store)(nil)
	_ OverviewReader     = (*overview.Store)(nil)
	_ DigestReader       = (*digest.Store)(nil)
	_ NameLookup         = (*people.Directory)(nil)
	_ ProfileLookup      = (*people.Directory)(nil)
	_ DecisionReader     = (*remediation.Store)(nil)
	_ ConversationReader = (*memory.Conversation)(nil)
	_ FixDecider         = (*approval.Flow)(nil)
	_ ThreadAsker        = (*slackapp.App)(nil)
	_ SessionStore       = (*users.Sessions)(nil)
	_ Throttle           = (*users.Throttle)(nil)
)
