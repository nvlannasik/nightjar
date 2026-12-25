package slackapp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/slack"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

const rcaHigh = "*🚨 Severity:* `High`\n\n*📍 Root Cause*\nPool exhausted.\n\n*📊 Evidence*\nlogs.\n\n*📈 Confidence:* `High` — sure."

func TestAMentionIsAnsweredOnTheLightRouteUnderItsMarkerAndBudget(t *testing.T) {
	g := newRig(t)
	g.inv.answer = "Semua pod sehat."
	g.inv.meta = &loop.RunMeta{DurationMs: 4200, Rounds: 2, ToolCalls: 1, Model: "m", Backend: "b", Route: "light"}
	g.mention("U1", "pods di sample-apps apa aja", "")
	calls := g.inv.calls()
	if len(calls) != 1 {
		t.Fatalf("model calls: %d", len(calls))
	}
	c := calls[0]
	if c.Thread != "100.9" || !strings.HasPrefix(c.Message, "[USER MESSAGE — conversation mode by default") || !strings.HasSuffix(c.Message, "]\npods di sample-apps apa aja") {
		t.Errorf("asked %q in %q", c.Message, c.Thread)
	}
	o := c.Opts
	if o.Mode != loop.ModeConversation || o.Route != llm.RouteLight || o.MaxToolRounds == nil || *o.MaxToolRounds != 2 {
		t.Errorf("options %+v: want conversation, light, MENTION_TOOL_ROUNDS", o)
	}
	got := g.texts()
	if len(got) != 2 || got[0] != ":pepe-hacker: On it..." || !strings.HasPrefix(got[1], "Semua pod sehat.\n\n_") {
		t.Fatalf("posts %q", got)
	}
	for _, p := range g.slack.Of(slackx.MethodPost) {
		if p.ThreadTS != "100.9" {
			t.Errorf("a post outside the thread: %+v", p)
		}
	}
}

func TestAnInvestigationRequestKeepsTheFullBudgetAndTheHeavyRoute(t *testing.T) {
	g := newRig(t)
	g.mention("U1", "kenapa checkout-gateway restart terus", "")
	o := g.inv.calls()[0].Opts
	if o.Mode != loop.ModeInvestigation || o.Route != "" || o.MaxToolRounds != nil {
		t.Errorf("options %+v: want investigation, heavy by omission, no cap", o)
	}
}

// MentionBudget's bool, not n == 0: a configured cap of 0 is a cap.
func TestAMentionCapOfZeroIsStillACap(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.MentionToolRounds = 0 })
	g.mention("U1", "pods di sample-apps apa aja", "")
	if o := g.inv.calls()[0].Opts; o.MaxToolRounds == nil || *o.MaxToolRounds != 0 {
		t.Errorf("MaxToolRounds %v: a cap of 0 must not read as unlimited", o.MaxToolRounds)
	}
}

func TestTheThreadsAlertIsRestatedNextToTheQuestion(t *testing.T) {
	g := newRig(t)
	g.incs.identity = &incidentsIdentity
	g.mention("U1", "apa itu?", "50.0")
	if m := g.inv.calls()[0].Message; !strings.Contains(m, "This thread is about the KubePodCrashLooping incident in namespace `kube-system`") {
		t.Errorf("message %q", m)
	}
}

func TestAnRCAReplyIsACardAndTheThreadIsMarked(t *testing.T) {
	g := newRig(t)
	g.inv.answer = rcaHigh
	g.inv.meta = &loop.RunMeta{DurationMs: 1000, Rounds: 3, ToolCalls: 2, Model: "m", Backend: "b", Route: "heavy"}
	g.mention("U1", "kenapa pool habis", "")
	posts := g.slack.Of(slackx.MethodPost)
	card := posts[len(posts)-1]
	if !strings.HasPrefix(card.Blocks, `[{"type":"header"`) || !strings.Contains(card.Blocks, "3 rounds") {
		t.Fatalf("not a card: %+v", card)
	}
	if has, _ := g.mem.HasRca(ctx, "100.9"); !has {
		t.Error("markRcaSent was not called")
	}
}

func TestALongConversationReplyIsSplitWithTheFooterOnTheLastPartOnly(t *testing.T) {
	g := newRig(t)
	g.inv.answer = strings.Repeat("baris log panjang yang berulang\n", 250)
	g.inv.meta = &loop.RunMeta{DurationMs: 1000, Rounds: 1, Model: "m", Backend: "b", Route: "light"}
	g.mention("U1", "tampilkan log", "")
	posts := g.texts()[1:] // after "On it"
	if len(posts) < 2 {
		t.Fatalf("one part for %d chars", len(g.inv.answer))
	}
	for i, p := range posts {
		if last := i == len(posts)-1; strings.Contains(p, "\n\n_") != last {
			t.Errorf("part %d: footer = %v", i, !last)
		}
	}
}

func TestACardPromiseSentenceIsDroppedAndAnRCAShapedChatIsReformatted(t *testing.T) {
	g := newRig(t)
	g.inv.answer = "Deletion needs approval. An action card to remove this Service will be posted for your approval shortly."
	g.mention("U1", "hapus service itu", "")
	if got := g.texts(); strings.Contains(got[1], "shortly") || !strings.Contains(got[1], "needs approval") {
		t.Errorf("reply %q", got[1])
	}
	leak := newRig(t)
	leak.inv.answer = "*🚨 Severity:* `Low`\n\n*📍 Root Cause*\nX.\n\n*📊 Evidence*\nY.\n\n*📈 Confidence:* `High` — z."
	leak.reform = func(string) string { return "Singkatnya: aman." }
	leak.mention("U1", "cek singkat", "")
	if got := leak.texts(); got[len(got)-1] != "Singkatnya: aman." || len(leak.slack.Of(slackx.MethodPost)) != 2 {
		t.Errorf("a conversation-mode mention that leaked the RCA template is rewritten, not shipped: %q", got)
	}
}

func TestALowConfidenceRCAPingsOnCall(t *testing.T) {
	g := newRig(t)
	g.inv.answer = strings.Replace(rcaHigh, "`High` — sure", "`Low` — unsure", 1)
	g.mention("U1", "kenapa pool habis", "")
	got := g.texts()
	if last := got[len(got)-1]; last != "⚠️ <@U-ONCALL> Agent confidence is *Low* — human review recommended." {
		t.Errorf("last post %q", last)
	}
}

func TestTheProposerGetsThePreviousReplyAndTheOfferMemoryStillHolds(t *testing.T) {
	g := newRig(t)
	_ = g.mem.Append(ctx, "100.0", wire.Message{Role: "user", Content: wire.Content{Text: "q"}})
	_ = g.mem.Append(ctx, "100.0", wire.Message{Role: "assistant", Content: wire.Content{Text: "Earlier findings."}})
	g.inv.answer = "Siap."
	g.inv.do = func(c context.Context, _ loop.InvestigateOptions) {
		_ = g.mem.Append(c, "100.0", wire.Message{Role: "assistant", Content: wire.Content{Text: "Siap.\n[OFFER] restart deployment/web"}})
	}
	g.mention("U1", "ya", "100.0")
	if len(g.prop.calls) != 1 {
		t.Fatalf("proposals: %d", len(g.prop.calls))
	}
	p := g.prop.calls[0]
	if p.PreviousReply != "Earlier findings." || !strings.Contains(p.Offer, "[OFFER] restart deployment/web") || p.UserText != "ya" || p.Reply != "Siap." || p.IsRCA {
		t.Errorf("proposal %+v", p)
	}
}

func TestOneRoundNoticeIsPostedOnTheFirstToolRoundAndRemovedWithTheAnswer(t *testing.T) {
	g := newRig(t)
	g.inv.rounds = [][]string{{"k8s_list_pods"}, {"k8s_list_pods", "loki_query"}}
	g.mention("U1", "pods apa aja", "")
	posts := g.slack.Of(slackx.MethodPost)
	if len(posts) < 2 || posts[1].Text != ":spinthinking: Round 1 — k8s_list_pods" {
		t.Fatalf("posts %v", g.texts())
	}
	if up := g.slack.Of(slackx.MethodUpdate); len(up) != 1 || up[0].Text != ":spinthinking: Round 2 — k8s_list_pods, loki_query" || up[0].TS != posts[1].TS {
		t.Errorf("updates %+v", up)
	}
	if del := g.slack.Of(slackx.MethodDelete); len(del) != 1 || del[0].TS != posts[1].TS {
		t.Errorf("the notice must be deleted, not left saying Round 2: %+v", del)
	}
	quiet := newRig(t)
	quiet.mention("U1", "apa kabar", "")
	if len(quiet.slack.Of(slackx.MethodUpdate))+len(quiet.slack.Of(slackx.MethodDelete)) != 0 || len(quiet.texts()) != 2 {
		t.Errorf("a no-tool answer posts nothing extra: %v", quiet.texts())
	}
}

func TestAFailedModelCallPostsTheErrorLine(t *testing.T) {
	g := newRig(t)
	g.inv.err = errors.New("boom")
	g.mention("U1", "pods apa aja", "")
	got := g.texts()
	if want := llm.UserFacingError(errors.New("boom"), llm.WorkMention); len(got) != 2 || got[1] != want {
		t.Fatalf("posts %q, want the line %q", got, want)
	}
}

// A Go panic kills the pod; TS's try/catch ended in the error line.
func TestAPanicInTheTurnIsTheErrorLineAndTheProcessSurvives(t *testing.T) {
	g := newRig(t)
	g.inv.do = func(context.Context, loop.InvestigateOptions) { panic("kaboom") }
	g.mention("U1", "pods apa aja", "")
	got := g.texts()
	if len(got) != 2 || !strings.Contains(got[1], "kaboom") {
		t.Fatalf("posts %q", got)
	}
	if n := len(g.work.Drain(time.Millisecond)); n != 0 {
		t.Errorf("the turn is still tracked: %d", n)
	}
}

func TestAMentionTurnHoldsASemaphoreSlotWhileItRuns(t *testing.T) {
	sem := slack.NewSemaphore(1)
	g := newRig(t, func(d *Deps) { d.Sem = sem })
	running, release := make(chan struct{}), make(chan struct{})
	g.inv.do = func(context.Context, loop.InvestigateOptions) { close(running); <-release }
	g.app.Mention(ctx, slackx.Mention{User: "U1", Channel: "C1", TS: "1.1", Text: "<@B> pods apa aja"})
	<-running
	if trySlot(sem, 50*time.Millisecond) {
		t.Fatal("the running turn holds no slot")
	}
	close(release)
	g.app.Wait()
	if !trySlot(sem, 5*time.Second) {
		t.Error("the slot was not given back")
	}
}

func trySlot(s *slack.Semaphore, within time.Duration) bool {
	c, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	return s.Acquire(c) == nil
}

// Two mentions in one thread run in the order they came; the second starts when the first is over.
func TestTwoMentionsInAThreadRunInOrder(t *testing.T) {
	g := newRig(t)
	first, release := make(chan struct{}), make(chan struct{})
	g.inv.do = func(_ context.Context, _ loop.InvestigateOptions) {
		select {
		case <-first:
		default:
			close(first)
			<-release
		}
	}
	g.app.Mention(ctx, slackx.Mention{User: "U1", Channel: "C1", TS: "5.1", ThreadTS: "5.0", Text: "<@B> satu"})
	<-first
	g.app.Mention(ctx, slackx.Mention{User: "U1", Channel: "C1", TS: "5.2", ThreadTS: "5.0", Text: "<@B> dua"})
	if n := len(g.inv.calls()); n != 1 {
		t.Fatalf("the second ran beside the first: %d calls", n)
	}
	close(release)
	g.app.Wait()
	c := g.inv.calls()
	if len(c) != 2 || !strings.HasSuffix(c[0].Message, "satu") || !strings.HasSuffix(c[1].Message, "dua") {
		t.Errorf("order %v", c)
	}
}

// Review Focus 3 for mentions: the drain cuts the turn, it is named once as mention work, and no
// error line is posted whatever the run ended with.
func TestADrainCutsAMentionTurnWithoutAnErrorLine(t *testing.T) {
	for name, ended := range map[string]func(context.Context) error{
		"the context's own error":     func(c context.Context) error { return c.Err() },
		"an error that wraps nothing": func(context.Context) error { return errors.New("every backend failed: context canceled") },
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			fired := make(chan time.Time)
			g.work.Timer = func(time.Duration) (<-chan time.Time, func()) { return fired, func() {} }
			started := make(chan struct{})
			g.inv.do = func(c context.Context, _ loop.InvestigateOptions) { close(started); <-c.Done(); g.inv.err = ended(c) }
			g.app.Mention(ctx, slackx.Mention{User: "U1", Channel: "C1", TS: "7.1", ThreadTS: "7.0", Text: "<@B> pods apa aja"})
			<-started
			res := make(chan []slack.Accepted)
			go func() { res <- g.work.Drain(40 * time.Second) }()
			fired <- time.Now()
			cut := <-res
			g.app.Wait()
			if len(cut) != 1 || cut[0] != (slack.Accepted{Channel: "C1", ThreadTs: "7.0", Kind: slack.KindMention}) {
				t.Fatalf("cut %+v", cut)
			}
			(&slack.CutNotifier{Poster: g.slack}).Notify(context.Background(), cut)
			got := g.texts()
			if len(got) != 2 || got[1] != slack.RestartNotice[slack.KindMention] {
				t.Fatalf("posts %q: On it, then the one restart notice, no error line", got)
			}
		})
	}
}

// The correlation id is the Slack thread id: what joins the agent log to the thread, for the model call
// and for the proposal that follows it.
func TestTheCorrelationIDIsTheSlackThreadID(t *testing.T) {
	g := newRig(t)
	var inModel, inProposal string
	g.inv.do = func(c context.Context, _ loop.InvestigateOptions) { inModel = logger.CorrelationID(c) }
	g.app.Proposer = proposerFunc(func(c context.Context, _ MentionProposal) { inProposal = logger.CorrelationID(c) })
	g.mention("U1", "pods apa aja", "77.0")
	if inModel != "77.0" || inProposal != "77.0" {
		t.Errorf("model turn %q, proposal %q", inModel, inProposal)
	}
}

type proposerFunc func(context.Context, MentionProposal)

func (f proposerFunc) ProposeAfterMention(c context.Context, p MentionProposal) { f(c, p) }

// What the model said before the report is not in the card or in the text the proposal reads.
func TestTalkBeforeAnRCAReplyIsNotPosted(t *testing.T) {
	g := newRig(t)
	g.inv.answer = "Let me write the analysis now.\n" + rcaHigh
	g.mention("U1", "kenapa pool habis", "")
	posts := g.slack.Of(slackx.MethodPost)
	if card := posts[len(posts)-1]; strings.Contains(card.Blocks, "Let me write") || strings.Contains(card.Text, "Let me write") || !strings.Contains(card.Blocks, "Pool exhausted") {
		t.Errorf("posted %+v", card)
	}
}
