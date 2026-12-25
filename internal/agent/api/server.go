// Package api is the dashboard's REST API: handlers behind the generated strict server (api/openapi.yaml).
package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/bench"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/hosts"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/onboarding"
	"github.com/nvlannasik/nightjar/internal/agent/overview"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/passhash"
)

// Deps is what the handlers need; the real stores satisfy the interfaces, tests pass fakes.
type Deps struct {
	Users    UserStore
	Sessions SessionStore
	Throttle Throttle
	// Incidents reads the dashboard's data; Clusters is the registry's names in strict mode, else nil.
	Incidents IncidentReader
	Clusters  []string
	// What one incident's page reads beside the incident itself. Prices is by backend name (llm.BackendPrices);
	// TracingURL is the tracing UI's base, "" for none.
	Remediations RemediationReader
	Usage        UsageReader
	Trace        TraceReader
	Postmortems  PostmortemReader
	Overview     OverviewReader
	Digests      DigestReader
	Names        NameLookup
	// Profiles and Decisions are the People page's: Slack's profiles of ids, and the last 30 days of clicks.
	Profiles  ProfileLookup
	Decisions DecisionReader
	// Decider is the approval flow, looked up when asked (it is built after the API); nil, or returning nil, is
	// an agent with no remediation flow, and a decision is then 503.
	Decider func() FixDecider
	// Asker takes a question from the dashboard into its Slack thread, looked up when asked (the Slack app is built
	// after the API); nil, or returning nil, is an agent with no Slack app, and a question is then 503.
	Asker func() ThreadAsker
	// Skills is the loaded playbook registry, looked up when asked (it is built after the API); BenchHistory is bench.History, parsed on first use.
	Skills       func() *skills.Registry
	BenchHistory []byte
	// Recall and Conversations are what the agent remembers: its recall text per alert key, and the window of
	// each Slack thread (Valkey, or this process). Either nil reads as unreachable.
	Recall        RecallReader
	Conversations ConversationReader
	// Hosts is what the Hosts page reads and HostClusters the clusters it reads them from; both are read only.
	Hosts        hosts.Source
	HostClusters hosts.Clusters
	// Topology: the process's configuration, its router registry (nil unless the provider is the router, or
	// RoutesErr says why not) and the local MCP server's tool list, read when asked: the API is built before
	// the MCP client is. Model is the onboarding cache's Peek, which never waits; nil is none built yet.
	Config     config.Config
	Routes     *llm.Registry
	RoutesErr  error
	LocalTools func(ctx context.Context) ([]wire.ToolDefinition, error)
	Model      func(ctx context.Context, cluster, ns string) *onboarding.ClusterModel
	Prices     map[string]llm.Price
	TracingURL string
	Now        func() time.Time
	Log        *slog.Logger
	// Verify and Hash default to passhash's; tests wrap them to count calls or answer ErrBusy.
	Verify func(password, encoded string) (bool, error)
	Hash   func(password string) (string, error)
}

// Server serves /api/v1.
type Server struct {
	d Deps
	// inflight holds the users.BackoffKey of each sign-in or password check between Wait and Fail/Succeed.
	// In-process only, which is right while the agent runs a single replica.
	inflight  sync.Map
	slots     chan struct{} // one per request in flight, maxInFlight in all
	exports   chan struct{} // the one trace export at a time: one at the cap holds about 48 MB, the pod 512 Mi
	openCache *ttlCache[struct{}, openCount]
	overCache *ttlCache[overviewKey, overview.Overview]
	// hostsCache holds the one model behind the three hosts operations (E1).
	hostsCache *ttlCache[struct{}, hosts.Model]
	toolsCache *ttlCache[struct{}, []wire.ToolDefinition]
	// harnessCache holds the one answer of the Harness page.
	harnessCache *ttlCache[struct{}, trace.Harness]
	benchRuns    func() []bench.Run               // the history, parsed once
	invCache     *ttlCache[string, gen.Inventory] // by cluster
	dummy        string                           // a real hash no password matches, verified for unknown users so they cost the same time
}

// New fills Deps' defaults (the clock, the logger). It fails when the dummy hash cannot be made: sign-in
// of unknown users would then differ in timing, so the server must not start.
func New(d Deps) (*Server, error) {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Verify == nil {
		d.Verify = passhash.Verify
	}
	if d.Hash == nil {
		d.Hash = passhash.Hash
	}
	s := &Server{d: d, slots: make(chan struct{}, maxInFlight), exports: make(chan struct{}, 1), openCache: newTTLCache[struct{}, openCount](openCountTTL, d.Now, requestBudget),
		overCache:    newTTLCache[overviewKey, overview.Overview](overviewTTL, d.Now, requestBudget).bounded(overviewEntries),
		hostsCache:   newTTLCache[struct{}, hosts.Model](hostsTTL, d.Now, hostsBudget),
		toolsCache:   newTTLCache[struct{}, []wire.ToolDefinition](clustersTTL, d.Now, requestBudget),
		harnessCache: newTTLCache[struct{}, trace.Harness](harnessTTL, d.Now, requestBudget),
		invCache:     newTTLCache[string, gen.Inventory](clustersTTL, d.Now, budgetOf("getClusterInventory"))}
	s.invCache.shareFailure = true
	s.benchRuns = sync.OnceValue(func() []bench.Run { return bench.Parse(d.BenchHistory) })
	var err error
	if s.dummy, err = d.Hash("nightjar dummy password"); err != nil {
		return nil, fmt.Errorf("api: cannot make the dummy password hash: %w", err)
	}
	return s, nil
}

// Handler serves /api/v1: recover, the in-flight and body caps, the route's time budget (10 s unless routes.go
// says more), 404/405, the session and CSRF gate (all around the whole generated handler, so an anonymous request is 401 before any body or path
// parameter is parsed), then the generated router, whose strict middleware applies the role check.
func (s *Server) Handler() http.Handler {
	strict := gen.NewStrictHandlerWithOptions(&handlers{Server: s}, []gen.StrictMiddlewareFunc{roleMiddleware},
		gen.StrictHTTPServerOptions{RequestErrorHandlerFunc: writeBadRequest, ResponseErrorHandlerFunc: writeAPIError})
	h := gen.HandlerWithOptions(strict, gen.StdHTTPServerOptions{BaseURL: "/api/v1", ErrorHandlerFunc: writeBadRequest})
	return s.recoverer(s.gate(h))
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.d.Log.ErrorContext(r.Context(), "api panic", "panic", v)
				writeError(w, http.StatusInternalServerError, "internal", "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// handlers is the generated StrictServerInterface: auth.go and users.go hold the operations.
type handlers struct{ *Server }
