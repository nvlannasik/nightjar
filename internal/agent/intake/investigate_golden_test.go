package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/alerts"
	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/loop"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// testdata/investigate_golden.json is what the REAL TS investigateAlertInBackground, postRca,
// WarnIfUngrounded and NotifyIfLowConfidence did over fakes: every Slack call, the message and options
// the model got, the gates, the stored row (a scratch generator, never committed). Never edited by hand.
type (
	invVM struct {
		Host  string
		Units []string
	}
	invCall struct {
		Method   string
		Refused  bool
		ThreadTs string `json:"thread_ts"`
		Ts       string
		Text     string
		Blocks   *string
	}
	invStored struct {
		Labels         map[string]string
		Rca, Channel   string
		ThreadTs       string
		AlertSeverity  *string
		Changes        json.RawMessage
		Subjects       []string
		AlertStartedAt string
	}
	invInvestigate struct {
		ThreadId      string
		Message       string
		Opts          struct{ Mode, Trigger, Grounding, Namespace string }
		Cluster       any
		VM            *invVM
		MaxIterations *int
	}
	invLog struct {
		Gates       [][]string
		Stored      *invStored
		MarkRepeat  []int64
		Bound       []string
		Propose     []any
		Investigate *invInvestigate
		Collect     *struct {
			At       string
			Subjects []string
			ThreadId string
		}
	}
	invInput struct {
		Labels                                                  map[string]string
		Delegation                                              string
		Severity                                                *string
		Notice                                                  string
		Changes, Prior, Memory, Meta, Progress, FailInvestigate bool
		Clusters                                                *struct {
			Local  string
			Strict bool
			Names  []string
		}
		VM         *invVM
		FailBlocks string
	}
	invCase struct {
		Name      string
		AnswerRef *string
		Answer    string
		Low       bool
		Input     invInput
		Calls     []invCall
		Log       invLog
	}
	invGolden struct {
		Timeline changes.ChangeTimeline
		Cases    []invCase
	}
)

var errBoom = errors.New("boom: model unreachable")

func loadInvGolden(t *testing.T) invGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/investigate_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g invGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) != 9 {
		t.Fatalf("golden has %d cases, want 9", len(g.Cases))
	}
	return g
}

// scenario sets a rig up the way the TS generator's fakes were.
func (c invCase) scenario(t *testing.T, g invGolden, collected *[]string) (*world, *rig) {
	in := c.Input
	reg := cluster.Registry{}
	if in.Clusters != nil {
		reg = cluster.Registry{Local: in.Clusters.Local, Strict: in.Clusters.Strict, Names: in.Clusters.Names}
	}
	w := newWorld(t, withReg(reg))
	rg := newRig(w, func(d *WorkerDeps) {
		d.ToolNames = func(context.Context) []string { return []string{"k8s_list_pods", "loki_query"} }
		d.Collect = func(_ context.Context, _ map[string]string, alertAt time.Time, subjects []string, thread string) (*changes.ChangeTimeline, error) {
			*collected = append(*collected, alertAt.UTC().Format("2006-01-02T15:04:05.000Z"), strings.Join(subjects, ","), thread)
			if !in.Changes {
				return nil, nil
			}
			tl := g.Timeline
			return &tl, nil
		}
		if in.VM != nil {
			d.VMFor = func(context.Context, map[string]string) *loop.VMTarget {
				return &loop.VMTarget{Host: in.VM.Host, Units: in.VM.Units}
			}
		}
	})
	rg.run.answer = c.Answer
	if c.AnswerRef != nil {
		rg.run.answer = answerOf(t, *c.AnswerRef)
		if c.Low {
			rg.run.answer = strings.Replace(rg.run.answer, "Confidence:* `Medium`", "Confidence:* `Low`", 1)
		}
	}
	if in.FailInvestigate {
		rg.run.err = errBoom
	}
	if in.Meta {
		rg.run.meta = &loop.RunMeta{DurationMs: 71_400, Rounds: 6, ToolCalls: 11, Backend: "glm-octa", Model: "glm-5", Route: "heavy"}
	}
	if in.Progress {
		rg.run.rounds = [][]string{{"prometheus_query", "loki_query_range"}, {}}
	}
	if in.Memory {
		rg.inc.recall = "## Prior incidents\n- #3 same alert, memory leak"
		rg.wk.Remediations = func(context.Context, map[string]string) string {
			return "## Previously remediated — same alert\n- 2026-10-01: restart — succeeded → never verified"
		}
	}
	if in.Prior {
		rg.inc.resolved = []incidents.RecentResolved{{ID: 12, CreatedAt: at("2026-10-13T04:10:00Z"), ResolvedAt: at("2026-10-13T06:10:00Z"),
			RootCause: "orders-api  OOM\nkilled at the 256Mi limit", GroupLabels: in.Labels, Subjects: []string{"orders-api"}}}
	}
	switch in.FailBlocks {
	case "once":
		w.poster.FailNext(slackx.MethodPost, "invalid_blocks", 1)
	case "always":
		w.poster.FailIf = func(c slackx.Call) error {
			if c.Blocks != "" {
				return &slackx.Error{Code: "invalid_blocks"}
			}
			return nil
		}
	}
	return w, rg
}

func (c invCase) job() Job {
	in := c.Input
	return Job{Channel: "C-ALERTS", ThreadTs: "1700000000.000001", IssueText: "ALERT TEXT for " + in.Labels["alertname"], Labels: in.Labels,
		Delegation: in.Delegation, AlertSeverity: in.Severity, NoticeTs: in.Notice,
		ChangeScope: alerts.ChangeScope{AlertAt: "2026-10-13T10:05:00.000Z", Subjects: []string{"orders-api", "orders-api-7d9-abcde"}, ServiceSubjects: []string{"orders-api"}},
		Running:     alerts.InFlightEntry{Key: IncidentKey(in.Labels), Channel: "C-ALERTS"}}
}

func TestAlertInvestigationEqualsTS(t *testing.T) {
	g := loadInvGolden(t)
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var collected []string
			w, rg := c.scenario(t, g, &collected)
			rg.start(c.job())
			compareCalls(t, c.Calls, w.poster.Calls())
			compareLog(t, c, rg, collected)
			if len(rg.r.Unstored().Snapshot()) != 0 {
				t.Error("the run is still registered after it ended")
			}
		})
	}
}

func compareCalls(t *testing.T, want []invCall, got []slackx.Call) {
	t.Helper()
	if len(want) != len(got) {
		t.Fatalf("%d Slack calls, TS made %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Method != w.Method || (g.Err != nil) != w.Refused || g.ThreadTS != w.ThreadTs || (w.Method == "update" && g.TS != w.Ts) || g.Text != w.Text {
			t.Errorf("call %d: got %s refused=%v thread=%q ts=%q text=%.80q, TS %s refused=%v thread=%q ts=%q text=%.80q",
				i, g.Method, g.Err != nil, g.ThreadTS, g.TS, g.Text, w.Method, w.Refused, w.ThreadTs, w.Ts, w.Text)
		}
		if (w.Blocks == nil) != (g.Blocks == "") || w.Blocks != nil && *w.Blocks != g.Blocks {
			t.Errorf("call %d: blocks differ from TS (got %d bytes, TS has blocks=%v)", i, len(g.Blocks), w.Blocks != nil)
		}
	}
}

func compareLog(t *testing.T, c invCase, rg *rig, collected []string) {
	t.Helper()
	l := c.Log
	var gates [][]string
	for _, g := range rg.gates.calls {
		gates = append(gates, []string{g.Thread, g.Name, g.Outcome, g.Detail})
	}
	if !reflect.DeepEqual(gates, l.Gates) && !(len(gates) == 0 && len(l.Gates) == 0) {
		t.Errorf("gates = %v, TS %v", gates, l.Gates)
	}
	compareInvestigate(t, l.Investigate, rg)
	compareStored(t, l, rg)
	if (l.Collect != nil) != (len(collected) > 0) || l.Collect != nil && !reflect.DeepEqual(collected, []string{l.Collect.At, strings.Join(l.Collect.Subjects, ","), l.Collect.ThreadId}) {
		t.Errorf("collect = %v, TS %+v", collected, l.Collect)
	}
	var bound []string
	if len(rg.mem.bound) > 0 {
		bound = rg.mem.bound[0][:]
	}
	if !reflect.DeepEqual(bound, l.Bound) {
		t.Errorf("thread bound to %v, TS %v", bound, l.Bound)
	}
	if (l.Propose != nil) != (len(rg.propose.calls) == 1) {
		t.Fatalf("proposals = %d, TS %v", len(rg.propose.calls), l.Propose)
	}
	if l.Propose != nil {
		p := rg.propose.calls[0]
		if p.Channel != l.Propose[0] || p.ThreadTs != l.Propose[1] || float64(p.IncidentID) != l.Propose[2] {
			t.Errorf("proposal = %+v, TS %v", p, l.Propose)
		}
	}
}

func compareInvestigate(t *testing.T, want *invInvestigate, rg *rig) {
	t.Helper()
	if want == nil || len(rg.run.opts) != 1 {
		t.Fatalf("model runs = %d, TS ran it %v", len(rg.run.opts), want != nil)
	}
	o := rg.run.opts[0]
	if rg.run.threads[0] != want.ThreadId || rg.run.messages[0] != want.Message {
		t.Errorf("the model was asked %q in %q, TS %q in %q", rg.run.messages[0], rg.run.threads[0], want.Message, want.ThreadId)
	}
	if string(o.Mode) != want.Opts.Mode || o.Trigger != want.Opts.Trigger || o.Grounding != want.Opts.Grounding || o.Namespace != want.Opts.Namespace {
		t.Errorf("options = %+v, TS %+v", o, want.Opts)
	}
	var cl any = "__undefined"
	if o.Cluster != nil {
		cl = *o.Cluster
		if *o.Cluster == "" {
			cl = nil
		}
	}
	if cl != want.Cluster {
		t.Errorf("cluster option = %v, TS %v", cl, want.Cluster)
	}
	if (o.VM == nil) != (want.VM == nil) || o.VM != nil && (o.VM.Host != want.VM.Host || !reflect.DeepEqual(o.VM.Units, want.VM.Units)) {
		t.Errorf("vm option = %+v, TS %+v", o.VM, want.VM)
	}
	if (o.MaxIterations == nil) != (want.MaxIterations == nil) || o.MaxIterations != nil && *o.MaxIterations != *want.MaxIterations {
		t.Errorf("maxIterations = %v, TS %v", o.MaxIterations, want.MaxIterations)
	}
}

func compareStored(t *testing.T, l invLog, rg *rig) {
	t.Helper()
	st := rg.inc.stored
	if (l.Stored != nil) != (len(st) == 1) {
		t.Fatalf("stored %d incidents, TS stored one: %v", len(st), l.Stored != nil)
	}
	if l.Stored == nil {
		return
	}
	got, w := st[0], l.Stored
	startedAt := got.AlertStartedAt.UTC().Format("2006-01-02T15:04:05.000Z")
	if !reflect.DeepEqual(got.Labels, w.Labels) || got.RCA != w.Rca || got.Channel != w.Channel || got.ThreadTs != w.ThreadTs ||
		!reflect.DeepEqual(got.AlertSeverity, w.AlertSeverity) || !reflect.DeepEqual(got.Subjects, w.Subjects) || startedAt != w.AlertStartedAt {
		t.Errorf("stored row differs from TS: %+v vs %+v", got, w)
	}
	gotChanges, _ := json.Marshal(got.Changes)
	var wantChanges bytes.Buffer
	_ = json.Compact(&wantChanges, w.Changes)
	if string(gotChanges) != wantChanges.String() {
		t.Errorf("stored changes = %s, TS %s", gotChanges, wantChanges.String())
	}
	if (len(l.MarkRepeat) > 0) != (len(rg.inc.repeats) == 1) || len(l.MarkRepeat) > 0 && (rg.inc.repeats[0] != [2]int64{l.MarkRepeat[0], l.MarkRepeat[1]}) {
		t.Errorf("repeat marks = %v, TS %v", rg.inc.repeats, l.MarkRepeat)
	}
}
