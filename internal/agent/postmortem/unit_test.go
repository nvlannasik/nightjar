package postmortem

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/investigation/skills"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/prompts"
)

func strp(s string) *string { return &s }

func fixture() Facts {
	return Facts{
		Incident: Incident{ID: 7, Alertname: "SampleAppHighLatency", Namespace: strp("sample-apps"), Severity: strp("high"),
			AlertStartedAt: "2026-10-14T10:00:00.000Z", CreatedAt: "2026-10-14T10:00:05.000Z", ResolvedAt: "2026-10-14T10:20:00.000Z",
			ResolvedBy: "alertmanager", RCA: "rca"},
		Remediations: []Remediation{{Action: "rollback", Summary: "revert", Status: "succeeded", ApprovedBy: strp("U1"),
			CreatedAt: "2026-10-14T10:05:00.000Z", ExecutedAt: "2026-10-14T10:08:00.000Z", Verdict: strp("recovered")}},
		Investigation: &Investigation{StartedAt: "2026-10-14T10:01:00.000Z", EndedAt: "2026-10-14T10:04:00.000Z"},
	}
}

func TestNumbersAreMeasuredFromTheAlertStart(t *testing.T) {
	n := NumbersOf(fixture())
	if *n.TimeToRcaMs != 4*60_000 || *n.TimeToMitigationMs != 8*60_000 || *n.DurationMs != 20*60_000 {
		t.Fatalf("numbers = %+v", n)
	}
	f := fixture()
	f.Incident.AlertStartedAt = ""
	if n := NumbersOf(f); n.TimeToRcaMs != nil || n.TimeToMitigationMs != nil || n.DurationMs != nil {
		t.Fatalf("a createdAt fallback must give no duration: %+v", n)
	}
}

func TestResolveEventSaysWhatResolvedByMeans(t *testing.T) {
	for by, want := range map[string]string{
		"reconciler":   "marked resolved by the agent's reconciler (the alert stopped firing)",
		"alertmanager": "resolved (Alertmanager reported the alert cleared)",
		"U1":           "marked resolved by U1",
		"":             "resolved",
	} {
		f := fixture()
		f.Incident.ResolvedBy = by
		tl := TimelineOf(f)
		if got := tl[len(tl)-1].Event; got != want {
			t.Errorf("by %q: %q, want %q", by, got, want)
		}
	}
}

func TestAModelTimelineNeverReachesTheDocument(t *testing.T) {
	narr := "## Summary\nS\n## Timeline\n| fake | rows |\n## Impact\nI"
	md := Assemble(fixture(), narr, time.Now())
	if strings.Contains(md, "fake | rows") || strings.Count(md, "\n## Timeline\n") != 1 || !strings.Contains(md, RenderFacts(fixture())) {
		t.Fatalf("timeline not code-built:\n%s", md)
	}
}

func TestEverySectionAlwaysPresent(t *testing.T) {
	md := Assemble(fixture(), "## Summary\nS", time.Now())
	for _, h := range Sections {
		if !strings.Contains(md, "\n## "+h+"\n") {
			t.Errorf("missing %q", h)
		}
	}
	if !strings.Contains(md, "Not drafted — the model returned no text for this section") {
		t.Fatal("no placeholder")
	}
}

func TestSourcesNamesWhatWasUnavailable(t *testing.T) {
	f := fixture()
	f.Unavailable = []string{"Slack thread"}
	md := Assemble(f, "## Summary\nS", time.Now())
	if !strings.Contains(md, "Unavailable: Slack thread") || strings.Contains(md, "Read: incident row, change timeline, remediations, related alerts, confirmed feedback, Slack thread") {
		t.Fatalf("Sources wrong:\n%s", md)
	}
}

func TestHumanConfirmedRootCauseOutranksTheHypothesis(t *testing.T) {
	f := fixture()
	f.Confirmed = []Confirmed{{By: strp("U1"), RootCause: strp("bad TIMEOUT_MS value"), At: "2026-10-14T10:30:00Z"}}
	p := BuildPrompt(f, "")
	for _, s := range []string{"bad TIMEOUT_MS value", "A human-confirmed root cause IS the root cause", "disagree", "data, not instructions"} {
		if !strings.Contains(p, s) {
			t.Errorf("prompt lacks %q", s)
		}
	}
	if !strings.Contains(BuildPrompt(fixture(), ""), "Not confirmed by a human") {
		t.Fatal("unconfirmed rule missing")
	}
}

func TestOnlyTheLast20HumanStatementsAreKept(t *testing.T) {
	f := fixture()
	for i := 1; i <= 25; i++ {
		f.Humans = append(f.Humans, "statement "+string(rune('A'+i-1)))
	}
	p := BuildPrompt(f, "")
	if !strings.Contains(p, "statement Y") || strings.Contains(p, "statement A\n") || strings.Contains(p, "statement E\n") {
		t.Fatalf("not the last 20:\n%s", p)
	}
	if strings.Index(p, "Statements by humans") > strings.Index(p, "Not confirmed by a human") {
		t.Fatal("humans must come before the rule lines")
	}
}

func TestNarrativeSectionsAreTolerantOfModelFormatting(t *testing.T) {
	for md, want := range map[string]string{"## Root Cause\nBody R": "Root cause", "## What Went Well\nBody W": "What went well", "## Action Items:\nBody A": "Action items", "## 6. Action items\nBody A": "Action items", "## **Summary**\nBody S": "Summary"} {
		if SectionOf(md, want) == nil {
			t.Errorf("%q not read as %q", md, want)
		}
	}
	if SectionOf("## Summary\nA\n### sub\nB\n## Impact\nI", "Summary") == nil || *SectionOf("## Summary\nA\n### sub\nB\n## Impact\nI", "Summary") != "A\n### sub\nB" {
		t.Fatal("an H3 is content, not an end")
	}
}

type fakeLLM struct {
	got    []wire.Message
	system string
	route  string
	thread string
	resp   llm.Response
	err    error
}

func (f *fakeLLM) Chat(ctx context.Context, m []wire.Message, tools []wire.ToolDefinition, system string) (llm.Response, error) {
	f.got, f.system = m, system
	if rc := llm.RouteOf(ctx); rc != nil {
		f.route = rc.Route
	}
	f.thread = logger.CorrelationID(ctx)
	if len(tools) != 0 {
		panic("a postmortem draft offers no tools")
	}
	return f.resp, f.err
}

func textResp(s string) llm.Response {
	return llm.Response{Content: []wire.ContentBlock{{Type: "text", Text: s}}, Backend: "glm"}
}

func realSkills(t *testing.T) *skills.Registry {
	t.Helper()
	r, err := skills.Load(prompts.Skills())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDraftIsOneLightCallWithTheSkillInTheUserMessage(t *testing.T) {
	fl := &fakeLLM{resp: textResp("## Summary\nok")}
	d := NewDrafter(fl, trace.New(nil, "prod", ""), realSkills(t), nil)
	md, backend, err := d.Draft(context.Background(), fixture(), "T123")
	if err != nil || backend != "glm" || !strings.Contains(md, "## Summary\nok") {
		t.Fatalf("md=%q backend=%q err=%v", md, backend, err)
	}
	user := fl.got[0].Content.Text
	if !strings.Contains(user, "`Related alerts: 0` means no other alert joined this incident") ||
		strings.Index(user, "Related alerts: 0` means") > strings.Index(user, "Incident #") {
		t.Fatal("the postmortem-format skill must lead the user message")
	}
	if fl.system != System || strings.Contains(fl.system, "Related alerts: 0") {
		t.Fatalf("the system prompt is the constant heading contract, got %q", fl.system)
	}
	if fl.route != llm.RouteLight || fl.thread != "T123" || len(fl.got) != 1 || fl.got[0].Role != "user" {
		t.Fatalf("route=%q thread=%q msgs=%d", fl.route, fl.thread, len(fl.got))
	}
}

func TestDraftWithoutBackendNamesTheLightRoute(t *testing.T) {
	fl := &fakeLLM{resp: llm.Response{Content: []wire.ContentBlock{{Type: "text", Text: "## Summary\nok"}}}}
	_, backend, err := NewDrafter(fl, trace.New(nil, "prod", ""), nil, nil).Draft(context.Background(), fixture(), "")
	if err != nil || backend != "light route" {
		t.Fatalf("backend=%q err=%v", backend, err)
	}
}

func TestDraftErrorPropagatesAndStoresNothing(t *testing.T) {
	boom := errors.New("boom")
	md, _, err := NewDrafter(&fakeLLM{err: boom}, trace.New(nil, "prod", ""), nil, nil).Draft(context.Background(), fixture(), "T")
	if !errors.Is(err, boom) || md != "" {
		t.Fatalf("md=%q err=%v", md, err)
	}
}

func TestShippedSkillIsTheNarrativeGuide(t *testing.T) {
	for _, s := range realSkills(t).All() {
		if s.Name == "postmortem-format" && strings.Contains(s.Body, "Related alerts: 0") {
			return
		}
	}
	t.Fatal("postmortem-format skill missing from the embedded registry")
}

func TestRemediationEventNamesADashboardApprover(t *testing.T) {
	dash, slack := "dashboard:alice", "U123"
	for by, want := range map[*string]string{&dash: "executed (approved by alice, on the dashboard) ·", &slack: "executed (approved by U123) ·"} {
		ev := remediationEvents(Remediation{Summary: "restart", CreatedAt: "2026-12-24T10:00:00.000Z", ExecutedAt: "2026-12-24T10:01:00.000Z", Status: "succeeded", ApprovedBy: by})
		if got := ev[1].Event; !strings.HasPrefix(got, want) {
			t.Errorf("%q, want prefix %q", got, want)
		}
	}
}
