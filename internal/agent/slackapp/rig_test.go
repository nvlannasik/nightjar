package slackapp

import (
	"context"
	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/intake"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/postmortem"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

var ctx = context.Background()

// fakeInv is the model: it records what it was asked and answers from a script.
type fakeInv struct {
	mu     sync.Mutex
	mem    *memory.Conversation
	asked  []asked
	answer string
	err    error
	meta   *loop.RunMeta
	rounds [][]string
	do     func(ctx context.Context, o loop.InvestigateOptions)
}

type asked struct {
	Thread, Message string
	Opts            loop.InvestigateOptions
}

func (f *fakeInv) Investigate(c context.Context, thread, msg string, o loop.InvestigateOptions) (string, error) {
	f.mu.Lock()
	f.asked = append(f.asked, asked{thread, msg, o})
	f.mu.Unlock()
	for i, tools := range f.rounds {
		if o.OnProgress != nil {
			o.OnProgress(i+1, tools)
		}
	}
	if f.do != nil {
		f.do(c, o)
	}
	if f.err != nil {
		return "", f.err
	}
	if f.meta != nil && o.OnComplete != nil {
		o.OnComplete(*f.meta)
	}
	return f.answer, nil
}

func (f *fakeInv) ThreadCluster(c context.Context, th string) string {
	cl, _ := f.mem.GetCluster(c, th)
	return cl
}

func (f *fakeInv) calls() []asked {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]asked(nil), f.asked...)
}

// fakeIncidents is the incident store's side of the app.
type fakeIncidents struct {
	mu       sync.Mutex
	byThread map[string]int64 // channel/thread
	identity *incidents.AlertIdentity
	root     map[int64]string
	stored   []incidents.Feedback
	findErr  error
}

func (f *fakeIncidents) ThreadAlertIdentity(context.Context, string, string) (*incidents.AlertIdentity, error) {
	return f.identity, nil
}

func (f *fakeIncidents) FindIncidentByThread(_ context.Context, ch, th string) (int64, error) {
	return f.byThread[ch+"/"+th], f.findErr
}

func (f *fakeIncidents) RootCauseOf(_ context.Context, id int64) (string, string, bool, error) {
	rc, ok := f.root[id]
	return "A", rc, ok, nil
}

func (f *fakeIncidents) StoreFeedback(_ context.Context, _ int64, fb incidents.Feedback) (incidents.FeedbackResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stored = append(f.stored, fb)
	return incidents.FeedbackStored, nil
}

type fakeStatuses struct {
	reply  incidents.StatusReply
	err    error
	got    []string
	during func() // runs inside SetStatus, after the UPDATE would have committed
}

func (f *fakeStatuses) SetStatus(_ context.Context, ch, th, by string, cmd incidents.StatusCommand) (incidents.StatusReply, error) {
	f.got = append(f.got, ch+"/"+th+"/"+by+"/"+string(cmd))
	if f.during != nil {
		f.during()
	}
	return f.reply, f.err
}

type fakeDedup struct{ cleared []map[string]string }

func (f *fakeDedup) Clear(_ context.Context, l map[string]string) { f.cleared = append(f.cleared, l) }

type fakeLearner struct {
	result string
	err    error
	args   [][]string
}

func (f *fakeLearner) Learn(_ context.Context, ch, th, user, trig, transcript, human string) (string, error) {
	f.args = append(f.args, []string{ch, th, user, trig, transcript, human})
	return f.result, f.err
}

type fakePM struct {
	mu       sync.Mutex
	facts    *postmortem.Facts
	factsErr error
	exists   bool
	storeErr error
	gotFacts []postmortem.Facts
	stores   []string // requestedBy|backend
	drafted  []string // thread
	draftErr error
	markdown string
}

func (f *fakePM) Facts(context.Context, int64) (*postmortem.Facts, error) { return f.facts, f.factsErr }
func (f *fakePM) Exists(context.Context, int64) bool                      { return f.exists }
func (f *fakePM) Store(_ context.Context, _ int64, by, _, backend string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stores = append(f.stores, by+"|"+backend)
	if f.storeErr != nil {
		return 0, f.storeErr
	}
	return 99, nil
}

func (f *fakePM) Draft(_ context.Context, facts postmortem.Facts, thread string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gotFacts = append(f.gotFacts, facts)
	f.drafted = append(f.drafted, thread)
	return f.markdown, "claude", f.draftErr
}

type fakeProposer struct {
	mu    sync.Mutex
	calls []MentionProposal
}

func (f *fakeProposer) ProposeAfterMention(_ context.Context, p MentionProposal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, p)
}

// rig is the app over fakes: a recording Slack, real conversation memory, a real intake.Worker for the
// reply post-processing.
type rig struct {
	t      *testing.T
	app    *App
	slack  *slackx.Fake
	mem    *memory.Conversation
	inv    *fakeInv
	incs   *fakeIncidents
	stat   *fakeStatuses
	dedup  *fakeDedup
	learn  *fakeLearner
	pm     *fakePM
	prop   *fakeProposer
	work   *slack.InFlightWork[slack.Accepted]
	reform func(string) string
}

func newRig(t *testing.T, mut ...func(*Deps)) *rig {
	t.Helper()
	g := &rig{t: t, slack: &slackx.Fake{}, mem: memory.New(nil), incs: &fakeIncidents{byThread: map[string]int64{}, root: map[int64]string{}},
		stat: &fakeStatuses{}, dedup: &fakeDedup{}, learn: &fakeLearner{result: "📚 learned"}, pm: &fakePM{markdown: "# md"}, prop: &fakeProposer{},
		work: slack.NewInFlightWork[slack.Accepted]()}
	g.inv = &fakeInv{mem: g.mem, answer: "ok"}
	g.reform = func(s string) string { return s }
	w := intake.NewWorker(intake.WorkerDeps{Memory: g.mem, Oncall: []string{"U-ONCALL"},
		Reformat: func(_ context.Context, s string) (string, error) { return g.reform(s), nil }})
	d := Deps{Poster: g.slack, Reader: g.slack, Shared: slack.Shared{Queue: slack.NewThreadQueue(nil), Work: g.work, Sem: slack.NewSemaphore(2)},
		Inv: g.inv, Replies: w, Mem: g.mem, Incidents: g.incs, Statuses: g.stat, Dedup: g.dedup, Learner: g.learn,
		Postmortems: g.pm, Drafter: g.pm, Proposer: g.prop, MentionToolRounds: 2, TourToolRounds: 6,
		Digest: func(context.Context, time.Time) (string, error) { return "*🩺 Daily health*", nil }}
	for _, m := range mut {
		m(&d)
	}
	w.Attach(intake.New(intake.Deps{Poster: g.slack, Shared: d.Shared, Dedup: alerts.NewDedup(nil), InFlight: alerts.NewInFlight(nil), Store: (*incidents.Store)(nil), Tools: struct{ mcpclient.Tools }{}, Investigator: w})) // the router shares the app's queue, slots and drain
	g.app = New(d)
	return g
}

// mention delivers an app_mention and waits for every turn it queued.
func (g *rig) mention(user, text, threadTS string) {
	g.t.Helper()
	g.app.Mention(ctx, slackx.Mention{User: user, Channel: "C1", TS: "100.9", ThreadTS: threadTS, Text: "<@BOT> " + text})
	g.app.Wait()
}

func (g *rig) texts() []string {
	var out []string
	for _, c := range g.slack.Of(slackx.MethodPost) {
		out = append(out, c.Text)
	}
	return out
}

// countReader counts the thread reads that reached Slack.
type countReader struct {
	slackx.Reader
	mu sync.Mutex
	n  int
}

func (c *countReader) Replies(ctx context.Context, ch, ts string) ([]slackx.Reply, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return c.Reader.Replies(ctx, ch, ts)
}

func (c *countReader) Message(ctx context.Context, ch, ts string) (slackx.Reply, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return c.Reader.Message(ctx, ch, ts)
}

var incidentsIdentity = incidents.AlertIdentity{Alertname: "KubePodCrashLooping", Namespace: "kube-system"}

// clearHook is a DedupClearer that runs f when a claim is released.
type clearHook func()

func (f clearHook) Clear(context.Context, map[string]string) { f() }
