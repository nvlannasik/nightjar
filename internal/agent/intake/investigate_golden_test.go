package intake

import (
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
	"github.com/nvlannasik/nightjar/pkg/jsstr"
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
		Log       json.RawMessage // TS's side-effect log, compared as data: a key one side drops fails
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
func (c invCase) scenario(t *testing.T, g invGolden, collected *map[string]any, vmFor *int) (*world, *rig) {
	in := c.Input
	reg := cluster.Registry{}
	if in.Clusters != nil {
		reg = cluster.Registry{Local: in.Clusters.Local, Strict: in.Clusters.Strict, Names: in.Clusters.Names}
	}
	w := newWorld(t, withReg(reg))
	rg := newRig(w, func(d *WorkerDeps) {
		d.ToolNames = func(context.Context) []string { return []string{"k8s_list_pods", "loki_query"} }
		d.Collect = func(_ context.Context, labels map[string]string, alertAt time.Time, subjects []string, thread string) (*changes.ChangeTimeline, error) {
			*collected = map[string]any{"labels": labels, "at": jsstr.ISOString(alertAt), "subjects": subjects, "threadId": thread}
			if !in.Changes {
				return nil, nil
			}
			tl := g.Timeline
			return &tl, nil
		}
		d.VMFor = func(context.Context, map[string]string) *loop.VMTarget {
			*vmFor++
			if in.VM == nil {
				return nil
			}
			return &loop.VMTarget{Host: in.VM.Host, Units: in.VM.Units}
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
			var collected map[string]any
			vmFor := 0
			w, rg := c.scenario(t, g, &collected, &vmFor)
			rg.start(c.job())
			compareCalls(t, c.Calls, w.poster.Calls())
			compareLog(t, c.Log, goLog(rg, collected, vmFor))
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

// compareLog compares the side effects as data, key by key: every key TS logged, and no other.
func compareLog(t *testing.T, raw json.RawMessage, got map[string]any) {
	t.Helper()
	want, _ := asAny(t, raw).(map[string]any)
	have, _ := asAny(t, got).(map[string]any)
	for k := range want {
		if _, ok := have[k]; !ok {
			t.Errorf("TS logged %q, the Go run does not compare it", k)
		}
	}
	for k, v := range have {
		if !reflect.DeepEqual(v, want[k]) {
			t.Errorf("%s = %v\n    TS %v", k, v, want[k])
		}
	}
}

// goLog is what the Go run did, in the shape the TS generator logged it.
func goLog(rg *rig, collected map[string]any, vmFor int) map[string]any {
	gates := []any{}
	for _, g := range rg.gates.calls {
		extra := g.Extra
		if extra == nil {
			extra = map[string]any{} // TS recordGate's default
		}
		gates = append(gates, []any{g.Thread, g.Name, g.Outcome, g.Detail, extra})
	}
	l := map[string]any{"gates": gates, "investigate": goInvestigate(rg), "stored": nil, "markRepeat": nil, "bound": nil,
		"propose": nil, "collect": nil, "vmFor": vmFor}
	if collected != nil {
		l["collect"] = collected
	}
	if st := rg.inc.stored; len(st) == 1 {
		s := st[0]
		l["stored"] = map[string]any{"labels": s.Labels, "rca": s.RCA, "channel": s.Channel, "threadTs": s.ThreadTs, "alertSeverity": s.AlertSeverity,
			"changes": s.Changes, "subjects": s.Subjects, "alertStartedAt": jsstr.ISOString(*s.AlertStartedAt)}
	}
	if r := rg.inc.repeats; len(r) == 1 {
		l["markRepeat"] = r[0][:]
	}
	if b := rg.mem.bound; len(b) > 0 {
		l["bound"] = b[0][:]
	}
	if p := rg.propose.calls; len(p) == 1 {
		l["propose"] = []any{p[0].Channel, p[0].ThreadTs, p[0].IncidentID, p[0].Labels}
	}
	return l
}

// goInvestigate is the model call as TS logged it: an unset cluster option is "__undefined" at the top
// level and absent from opts, a cluster the registry does not know ("") is null.
func goInvestigate(rg *rig) any {
	if len(rg.run.opts) != 1 {
		return len(rg.run.opts)
	}
	o := rg.run.opts[0]
	opts := map[string]any{"mode": string(o.Mode), "trigger": o.Trigger, "grounding": o.Grounding, "namespace": o.Namespace}
	inv := map[string]any{"threadId": rg.run.threads[0], "message": rg.run.messages[0], "opts": opts, "cluster": "__undefined", "vm": nil, "maxIterations": nil}
	if o.Cluster != nil {
		var cl any = *o.Cluster
		if *o.Cluster == "" {
			cl = nil
		}
		inv["cluster"], opts["cluster"] = cl, cl
	}
	if o.VM != nil {
		vm := map[string]any{"host": o.VM.Host, "units": o.VM.Units}
		inv["vm"], opts["vm"] = vm, vm
	}
	if o.MaxIterations != nil {
		inv["maxIterations"], opts["maxIterations"] = *o.MaxIterations, *o.MaxIterations
	}
	return inv
}

// asAny is v as JSON decoded into any (a json.RawMessage is decoded as is): both sides compared as data.
func asAny(t *testing.T, v any) any {
	t.Helper()
	b, ok := v.(json.RawMessage)
	if !ok {
		var err error
		if b, err = json.Marshal(v); err != nil {
			t.Fatal(err)
		}
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
