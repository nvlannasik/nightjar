package approval

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/intake"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	agentllm "github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/postmortem"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/internal/agent/slackapp"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// The 3d seams, plugged for real: a Flow is the intake.Worker's Proposer on the alert path, and the
// slackapp.App's Proposer and OnAction on the mention and button path. Remediation is scripted; everything
// else (the Worker, the Router, the App, the queue, the Fake Slack) is the production code.

var bg = context.Background()

func card(id int64) remediation.Card {
	return remediation.Card{ID: id, DryRunSummary: "validated", Proposal: gates.Proposal{Action: "k8s_rollout_restart", Namespace: "ns", Name: "web", Reason: "stuck", Summary: "rolling restart of `ns/web`"}}
}

func rcaAnswer(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../slack/blocks/testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Cases []struct{ Name, Answer string }
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	for _, c := range g.Cases {
		if c.Name == "alert-error-rate-proposal" {
			return c.Answer
		}
	}
	t.Fatal("no such golden answer")
	return ""
}

type answerRunner struct{ answer string }

func (r answerRunner) Investigate(context.Context, string, string, loop.InvestigateOptions) (string, error) {
	return r.answer, nil
}

type threadMem struct{}

func (threadMem) Get(context.Context, string) ([]wire.Message, error) { return nil, nil }
func (threadMem) MarkRcaSent(context.Context, string) error           { return nil }
func (threadMem) SetCluster(context.Context, string, string) error    { return nil }
func (threadMem) SetChannel(context.Context, string, string) error    { return nil }

type incMem struct{ recall string }

func (m incMem) Store(context.Context, incidents.Incident) (int64, error) { return 42, nil }
func (m incMem) RecallIncidents(context.Context, map[string]string, string) (string, error) {
	return m.recall, nil
}
func (incMem) ResolvedRecently(context.Context, string, int, *incidents.Scope) ([]incidents.RecentResolved, error) {
	return nil, nil
}
func (incMem) MarkRepeat(context.Context, int64, int64) error { return nil }

func TestAlertPathProposesThroughTheWorker(t *testing.T) {
	r := newRig(&scenario{})
	r.rem.s.Outcome = nil
	r.rem.card = func() remediation.Outcome { return card(7) }
	work := slack.NewInFlightWork[slack.Accepted]()
	shared := slack.Shared{Queue: slack.NewThreadQueue(nil), Sem: slack.NewSemaphore(2), Work: work}
	memory1700 := strings.Repeat("m", 1700)
	w := intake.NewWorker(intake.WorkerDeps{Runner: answerRunner{rcaAnswer(t)}, Memory: threadMem{}, Incidents: incMem{recall: memory1700}, Proposer: r.flow})
	router := intake.New(intake.Deps{Channel: "C-ALERTS", Poster: r.slack, InFlight: alerts.NewInFlight(nil), Dedup: alerts.NewDedup(nil), Store: (*incidents.Store)(nil), Tools: struct{ mcpclient.Tools }{}, Shared: shared, Investigator: w})
	w.Attach(router)
	labels := map[string]string{"alertname": "SampleAppHighErrorRate", "namespace": "sample-apps"}
	job := intake.Job{Channel: "C-ALERTS", ThreadTs: "1700.1", IssueText: "alert text", Labels: labels,
		Running: alerts.InFlightEntry{Key: intake.IncidentKey(labels), Channel: "C-ALERTS"}}
	router.Register(bg, job)
	w.Investigate(bg, job)
	router.Wait()

	if len(r.rem.proposes) != 1 {
		t.Fatalf("Propose called %d times, want once", len(r.rem.proposes))
	}
	call := r.rem.proposes[0].([]any)
	rca := call[2].(string)
	if call[0] != int64(42) || call[3].(map[string]any)["userRequested"] != false || call[3].(map[string]any)["threadId"] != "1700.1" {
		t.Errorf("call = %v: incident 42, not user-requested, thread 1700.1", call)
	}
	// TS cuts the recall block to 1600 characters before buildAlertProposalContext
	if !strings.Contains(rca, strings.Repeat("m", 1600)) || strings.Contains(rca, strings.Repeat("m", 1601)) {
		t.Errorf("the recall block was not cut to 1600 characters: %d m's in the context", strings.Count(rca, "m"))
	}
	if !strings.HasSuffix(rca, rcaAnswer(t)) || !strings.Contains(rca, "\n\n---\n\n") {
		t.Error("the context is memory, then ---, then the RCA")
	}
	posts := r.slack.Of(slackx.MethodPost)
	last := posts[len(posts)-1]
	if last.ThreadTS != "1700.1" || !strings.HasPrefix(last.Text, "🔧 Remediation needed: rolling restart") || !strings.Contains(last.Blocks, `"approve_remediation"`) {
		t.Errorf("last post = %+v: the card, in the alert's thread", last)
	}
	if len(r.cards.calls) != 1 || r.cards.calls[0].([]any)[0] != int64(7) {
		t.Errorf("RecordCard calls = %v", r.cards.calls)
	}
}

type seamIncidents struct{}

func (seamIncidents) ThreadAlertIdentity(context.Context, string, string) (*incidents.AlertIdentity, error) {
	return nil, nil
}
func (seamIncidents) FindIncidentByThread(context.Context, string, string) (int64, error) {
	return 0, nil
}
func (seamIncidents) RootCauseOf(context.Context, int64) (string, string, bool, error) {
	return "", "", false, nil
}
func (seamIncidents) StoreFeedback(context.Context, int64, incidents.Feedback) (incidents.FeedbackResult, error) {
	return "", nil
}

type seamPM struct{}

func (seamPM) Facts(context.Context, int64) (*postmortem.Facts, error)             { return nil, nil }
func (seamPM) Exists(context.Context, int64) bool                                  { return false }
func (seamPM) Store(context.Context, int64, string, string, string) (int64, error) { return 0, nil }
func (seamPM) Draft(context.Context, postmortem.Facts, string) (string, string, error) {
	return "", "", nil
}

type seamInv struct{ answer string }

func (i seamInv) Investigate(context.Context, string, string, loop.InvestigateOptions) (string, error) {
	return i.answer, nil
}
func (seamInv) ThreadCluster(context.Context, string) string { return "" }

func slackApp(r *rig, answer string, mut ...func(*intake.WorkerDeps)) *slackapp.App {
	mem := memory.New(nil)
	wd := intake.WorkerDeps{Memory: mem}
	for _, m := range mut {
		m(&wd)
	}
	w := intake.NewWorker(wd)
	shared := slack.Shared{Queue: slack.NewThreadQueue(nil), Work: slack.NewInFlightWork[slack.Accepted](), Sem: slack.NewSemaphore(2)}
	w.Attach(intake.New(intake.Deps{Poster: r.slack, Shared: shared, Dedup: alerts.NewDedup(nil), InFlight: alerts.NewInFlight(nil), Store: (*incidents.Store)(nil), Tools: struct{ mcpclient.Tools }{}, Investigator: w}))
	return slackapp.New(slackapp.Deps{Shared: shared, Poster: r.slack, Reader: r.slack, Inv: seamInv{answer}, Replies: w, Mem: mem, Incidents: seamIncidents{},
		Postmortems: seamPM{}, Drafter: seamPM{}, Proposer: r.flow, OnAction: r.flow.OnAction, MentionToolRounds: 2, TourToolRounds: 6})
}

func TestMentionAndButtonsRouteThroughTheApp(t *testing.T) {
	r := newRig(&scenario{})
	r.rem.card = func() remediation.Outcome { return card(7) }
	app := slackApp(r, "Restarting `ns/web` will clear the stuck worker.")
	app.Mention(bg, slackx.Mention{User: "U1", Channel: "C1", TS: "100.9", ThreadTS: "100.1", Text: "<@BOT> restart web in ns"})
	app.Wait()
	if len(r.rem.proposes) != 1 {
		t.Fatalf("Propose called %d times: a request to restart is worth a proposal", len(r.rem.proposes))
	}
	call := r.rem.proposes[0].([]any)
	opts := call[3].(map[string]any)
	if call[0] != nil || opts["userRequested"] != true || opts["threadId"] != "100.1" || !strings.HasPrefix(call[2].(string), "User request: restart web in ns\n\nAgent reply:\n") {
		t.Errorf("call = %v: no incident, a human asked, the mention context", call)
	}
	cardPost := lastWith(r.slack.Of(slackx.MethodPost), "🔧 Remediation needed")
	if cardPost.ThreadTS != "100.1" {
		t.Fatalf("no card in the thread: %+v", r.slack.Calls())
	}
	// the click goes App.Action -> OnAction
	app.Action(bg, slackx.Action{ID: blocks.ApproveRemediation, Value: "7", User: "U1", Channel: "C1", TS: cardPost.TS, ThreadTS: "100.1"})
	if len(r.rem.execs) != 1 {
		t.Fatalf("Execute called %d times, want once", len(r.rem.execs))
	}
	ups := r.slack.Of(slackx.MethodUpdate)
	if len(ups) != 2 || !strings.HasPrefix(ups[0].Text, "⏳ Executing remediation 7") || ups[1].TS != cardPost.TS {
		t.Errorf("updates = %+v: progress, then the result, on the card", ups)
	}
}

func lastWith(calls []slackx.Call, prefix string) slackx.Call {
	for i := len(calls) - 1; i >= 0; i-- {
		if strings.HasPrefix(calls[i].Text, prefix) {
			return calls[i]
		}
	}
	return slackx.Call{}
}

// A model's own fault vocabulary skips nothing, a tour or a cleanup question skips the proposal call.
func TestMentionGateSkipsATourAndACapacityQuestion(t *testing.T) {
	for name, text := range map[string]string{"capacity": "what is unused here?", "tour": "explain what runs in the cluster"} {
		r := newRig(&scenario{})
		r.rem.card = func() remediation.Outcome { return card(7) }
		r.flow.ProposeAfterMention(bg, slackapp.MentionProposal{Channel: "C1", ThreadTs: "1.1", UserText: text,
			Reply: "pod web is CrashLoopBackOff and failing", PreviousReply: ""})
		if len(r.rem.proposes) != 0 {
			t.Errorf("%s: a proposal was asked for: %v", name, r.rem.proposes)
		}
	}
	// the same reply to a plain question IS worth a call (the model's own evidence, not a human's request)
	r := newRig(&scenario{})
	r.rem.card = func() remediation.Outcome { return card(7) }
	r.flow.ProposeAfterMention(bg, slackapp.MentionProposal{Channel: "C1", ThreadTs: "1.1", UserText: "how is web?", Reply: "pod web is CrashLoopBackOff and failing"})
	if len(r.rem.proposes) != 1 || r.rem.proposes[0].([]any)[3].(map[string]any)["userRequested"] != false {
		t.Errorf("proposes = %v: one call, not a human's request", r.rem.proposes)
	}
}

// The Offer the App hands over is the thread's last assistant TEXT: the [OFFER] line is parsed out of it.
func TestMentionOfferIsParsedFromTheLastAssistantText(t *testing.T) {
	r := newRig(&scenario{})
	r.flow.ProposeAfterMention(bg, slackapp.MentionProposal{Channel: "C1", ThreadTs: "1.1", UserText: "ya", Reply: "ok",
		PreviousReply: "findings", Offer: "Nothing declares it.\n[OFFER] k8s_delete_orphan `ns/Service/old`"})
	if len(r.rem.proposes) != 1 {
		t.Fatalf("proposes = %v", r.rem.proposes)
	}
	call := r.rem.proposes[0].([]any)
	opts := call[3].(map[string]any)
	if opts["offer"] != "k8s_delete_orphan `ns/Service/old`" || opts["userRequested"] != true || !strings.Contains(call[2].(string), "\n\nAgent offered: k8s_delete_orphan `ns/Service/old`") {
		t.Errorf("call = %v", call)
	}
}

func TestAnUnlistedUserExecutesNothing(t *testing.T) {
	r := newRig(&scenario{Approvers: []string{"UA"}})
	for _, id := range []string{blocks.ApproveRemediation, blocks.RejectRemediation} {
		if !r.flow.OnAction(bg, slackx.Action{ID: id, Value: "7", User: "U9", Channel: "C1", TS: "2.2", ThreadTS: "1.1"}) {
			t.Error("the click was not handled")
		}
	}
	if len(r.rem.execs) != 0 || len(r.rem.rejects) != 0 || len(r.rem.sched) != 0 {
		t.Errorf("execs %v rejects %v sched %v: an unlisted user decided something", r.rem.execs, r.rem.rejects, r.rem.sched)
	}
	eph := r.slack.Of(slackx.MethodEphem)
	if len(eph) != 2 || eph[0].User != "U9" || eph[0].Text != ":denied: You're not authorized to approve/reject remediations (SLACK_APPROVER_USERS)." {
		t.Errorf("ephemerals = %+v", eph)
	}
	if len(r.slack.Of(slackx.MethodUpdate)) != 0 {
		t.Error("the card was touched by a user who may not decide")
	}
}

func TestOtherButtonsAreNotOurs(t *testing.T) {
	r := newRig(&scenario{})
	if r.flow.OnAction(bg, slackx.Action{ID: "rca_confirm", Value: "7", User: "U1", Channel: "C1", TS: "2.2"}) {
		t.Error("a feedback button was claimed")
	}
}

// A click whose turn the drain cut mid-way posts no error. The write survives (Task 14's ruling: it runs
// on its own ctx), so a result that DID come back still lands on the card and schedules its check.
func TestACutTurnPostsNoError(t *testing.T) {
	// cut, and Execute failed because of it: nothing is posted but the progress line
	r := newRig(&scenario{ExecThrows: true})
	turn, cut := context.WithCancel(bg)
	r.rem.gate = cut
	r.flow.OnAction(turn, slackx.Action{ID: blocks.ApproveRemediation, Value: "7", User: "U1", Channel: "C1", TS: "2.2", ThreadTS: "1.1"})
	ups := r.slack.Of(slackx.MethodUpdate)
	if len(ups) != 1 || !strings.HasPrefix(ups[0].Text, "⏳") {
		t.Errorf("updates = %+v: after a cut only the progress line was posted, no error", ups)
	}
	if len(r.slack.Of(slackx.MethodPost)) != 0 {
		t.Error("a message was posted for a cut turn")
	}

	// cut, but the write finished: its result is not lost with the turn (a real client refuses on a dead ctx)
	r = newRig(&scenario{Exec: &execScript{Text: "✅ *Remediation executed*", Target: &remediation.Target{Namespace: "ns", Name: "app"}}})
	r.flow.Poster = deadCtxRefuses{r.slack}
	turn, cut = context.WithCancel(bg)
	r.rem.gate = cut
	r.flow.OnAction(turn, slackx.Action{ID: blocks.ApproveRemediation, Value: "7", User: "U1", Channel: "C1", TS: "2.2", ThreadTS: "1.1"})
	ups = r.slack.Of(slackx.MethodUpdate)
	if len(ups) != 2 || ups[1].Text != "✅ *Remediation executed*" || len(r.rem.sched) != 1 {
		t.Errorf("updates = %+v, scheduled %v: the executed result must land", ups, r.rem.sched)
	}
}

// Two clicks (a double click, or two replicas) run Execute twice and the claim runs the action once: the
// flow has no second path to a write, so the second click only shows the claim's refusal.
func TestAnApproveClickedTwiceExecutesOnce(t *testing.T) {
	r := newRig(&scenario{})
	var mu sync.Mutex
	claimed, wrote := false, 0
	r.rem.exec = func() remediation.ExecResult {
		mu.Lock()
		defer mu.Unlock()
		if claimed {
			return remediation.ExecResult{Text: "⚠️ This remediation was already handled by another approver or process."}
		}
		claimed, wrote = true, wrote+1
		return remediation.ExecResult{Text: "✅ *Remediation executed*", Target: &remediation.Target{Namespace: "ns", Name: "app"}}
	}
	click := slackx.Action{ID: blocks.ApproveRemediation, Value: "7", User: "U1", Channel: "C1", TS: "2.2", ThreadTS: "1.1"}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); r.flow.OnAction(bg, click) }()
	}
	wg.Wait()
	if wrote != 1 || len(r.rem.sched) != 1 {
		t.Errorf("wrote %d times, scheduled %d checks: want exactly one of each", wrote, len(r.rem.sched))
	}
	seen := map[string]int{}
	for _, u := range r.slack.Of(slackx.MethodUpdate) {
		seen[u.Text]++
	}
	if seen["⚠️ This remediation was already handled by another approver or process."] != 1 {
		t.Errorf("card texts = %v: the second click shows the claim's refusal", seen)
	}
}

// The poller posts a verdict to the card's thread, and closes an expired card with TS's two texts.
func TestPollPostsVerdictsAndClosesExpiredCards(t *testing.T) {
	s := &scenario{Due: []remediation.Post{{Channel: "C1", ThreadTS: "1.1", Text: "✅ *Verified*"}},
		Expired: []expired{{ID: 3, Channel: ptr("C1"), Ts: ptr("2.2"), ThreadTs: ptr("1.1"), Summary: "restart `a/b`"}}}
	r := newRig(s)
	r.flow.PollEvery = 5 * time.Millisecond
	done := make(chan struct{})
	ctx, stop := context.WithCancel(bg)
	go func() { r.flow.Poll(ctx); close(done) }()
	waitFor(t, func() bool { return len(r.slack.Of(slackx.MethodUpdate)) >= 1 })
	stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Poll did not return after its ctx ended")
	}
	posts := r.slack.Of(slackx.MethodPost)
	if len(posts) == 0 || posts[0].ThreadTS != "1.1" || posts[0].Text != "✅ *Verified*" {
		t.Errorf("posts = %+v", posts)
	}
	up := r.slack.Of(slackx.MethodUpdate)[0]
	want := ":hourglass: *Expired* — nobody approved this within the window, so it was closed: restart `a/b`. Nothing ran. Ask again if it still matters."
	if up.TS != "2.2" || up.Text != want {
		t.Errorf("update = %+v", up)
	}
	if !containsNote(r.notes.calls, "Post-remediation verification: ✅ *Verified*") || !containsNote(r.notes.calls, `The approval card for "restart `+"`a/b`"+`" EXPIRED`) {
		t.Errorf("notes = %v", r.notes.calls)
	}
}

// A panic inside a pass does not take the pod with it, and the next pass still runs.
func TestPollSurvivesAPanickingPass(t *testing.T) {
	r := newRig(&scenario{})
	var mu sync.Mutex
	passes := 0
	r.rem.due = func() remediation.Tick {
		mu.Lock()
		defer mu.Unlock()
		passes++
		if passes == 1 {
			panic("boom")
		}
		return remediation.Tick{}
	}
	r.flow.PollEvery = 5 * time.Millisecond
	ctx, stop := context.WithCancel(bg)
	defer stop()
	go r.flow.Poll(ctx)
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return passes >= 2 })
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func containsNote(notes []any, sub string) bool {
	for _, n := range notes {
		if strings.Contains(n.([]any)[1].(string), sub) {
			return true
		}
	}
	return false
}

func ptr(s string) *string { return &s }

// deadCtxRefuses is a Slack client: a call made on a finished ctx fails before it is sent.
type deadCtxRefuses struct{ *slackx.Fake }

func (d deadCtxRefuses) Update(ctx context.Context, m slackx.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return d.Fake.Update(ctx, m)
}

func TestNoteInAppendsASystemNote(t *testing.T) {
	mem := memory.New(nil)
	NoteIn(mem)(bg, "1.1", "An approval card was posted")
	h, err := mem.Get(bg, "1.1")
	if err != nil || len(h) != 1 || h[0].Role != "assistant" || h[0].Content.Text != "[system note] An approval card was posted" {
		t.Errorf("history = %+v (%v)", h, err)
	}
}

// Recaller fits intake.WorkerDeps.Remediations; an alert with no name has nothing to recall.
func TestRecallerFitsTheWorkerSeam(t *testing.T) {
	d := intake.WorkerDeps{Remediations: Recaller(remediation.NewStore(nil), cluster.Registry{})}
	if got := d.Remediations(bg, map[string]string{"namespace": "x"}); got != "" {
		t.Errorf("got %q", got)
	}
}

type rewriteLLM struct {
	out   string
	calls int
	route string
}

func (l *rewriteLLM) Chat(ctx context.Context, _ []wire.Message, _ []wire.ToolDefinition, _ string) (agentllm.Response, error) {
	l.calls++
	if rc := agentllm.RouteOf(ctx); rc != nil {
		l.route = rc.Route
	}
	return agentllm.Response{Response: wire.Response{Content: []wire.ContentBlock{{Type: "text", Text: l.out}}}}, nil
}

// intake.Reformatter is the Worker's Reformat on the mention reply path: a conversation-mode answer that
// leaks the RCA structure is rewritten once, on the light route, and its card promise is then scrubbed.
func TestReformatterPlugsIntoTheMentionReplyPath(t *testing.T) {
	r := newRig(&scenario{})
	llm := &rewriteLLM{out: "Short: web is fine. A card will be posted shortly."}
	app := slackApp(r, rcaAnswer(t), func(d *intake.WorkerDeps) { d.Reformat = intake.NewReformatter(llm, nil, nil).Reformat })
	app.Mention(bg, slackx.Mention{User: "U1", Channel: "C1", TS: "100.9", ThreadTS: "100.1", Text: "<@BOT> how is web?"})
	app.Wait()
	if llm.calls != 1 || llm.route != agentllm.RouteLight {
		t.Errorf("calls %d route %q: one light-route rewrite", llm.calls, llm.route)
	}
	reply := lastWith(r.slack.Of(slackx.MethodPost), "Short: web is fine.")
	if reply.ThreadTS != "100.1" || strings.Contains(reply.Text, "shortly") {
		t.Errorf("reply = %+v: the rewrite, with the card promise dropped", reply)
	}
}

// proposeAfterMention logs the decision on BOTH branches, the checks riding on the skip line (TS).
func TestMentionGateLogsBothBranches(t *testing.T) {
	var buf lockedBuf
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	r := newRig(&scenario{})
	r.flow.ProposeAfterMention(bg, slackapp.MentionProposal{Channel: "C1", ThreadTs: "7.7", UserText: "how is web?", Reply: "all good"})
	r.flow.ProposeAfterMention(bg, slackapp.MentionProposal{Channel: "C1", ThreadTs: "8.8", UserText: "restart web", Reply: "ok"})
	out := buf.String()
	skip, prop := "no proposal call for thread 7.7 — read-only question, no fault evidence in the answer | ", "proposing for thread 8.8 — the user asked for a change"
	if !strings.Contains(out, skip) || !strings.Contains(out, prop) {
		t.Errorf("log = %s", out)
	}
}

// lockedBuf: a goroutine of an earlier test may still be logging while the default logger is swapped.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// A swept execution gets one thread note, the card's blocks replaced, and the agent told.
func TestTickSaysAStuckExecutionOnce(t *testing.T) {
	r := newRig(&scenario{})
	w := remediation.Swept{ID: 5, Channel: "C1", TS: "2.2", ThreadTS: "1.1", Summary: "restart `a/b`"}
	r.rem.due = func() remediation.Tick { return remediation.Tick{Swept: []remediation.Swept{w}} }
	r.flow.Tick(bg)
	posts, ups := r.slack.Of(slackx.MethodPost), r.slack.Of(slackx.MethodUpdate)
	if len(posts) != 1 || posts[0].ThreadTS != "1.1" || posts[0].Text != remediation.SweptLine(w) {
		t.Fatalf("posts = %+v", posts)
	}
	if len(ups) != 1 || ups[0].TS != "2.2" || ups[0].Text != remediation.SweptLine(w) || ups[0].Blocks == "" {
		t.Errorf("updates = %+v", ups)
	}
	if !containsNote(r.notes.calls, "outcome is UNKNOWN") {
		t.Errorf("notes = %v", r.notes.calls)
	}
}
