package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/changes"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/postmortem"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
)

type fakeRem struct {
	recs []remediation.Record
	err  error
}

func (f *fakeRem) ForIncident(context.Context, int64) ([]remediation.Record, error) {
	return f.recs, f.err
}

type fakeUsage struct {
	lines  []usage.Line
	err    error
	thread string
}

func (f *fakeUsage) ForIncident(_ context.Context, _ int64, thread string) ([]usage.Line, error) {
	f.thread = thread
	return f.lines, f.err
}

type fakeTrace struct {
	events         []trace.Event
	otel           string
	errTL, errOtel error
	otelAsked      bool

	harness    trace.Harness
	drill      trace.GateDrill
	stored     []trace.Stored
	errHarness error // Harness, Gate and Export all fail with it
	harnessN   int   // Harness calls
	gateAsked  []string
	exportAsk  []string
	exportErr  error
	// exportHold, when set, makes Export tell exportIn it has started and wait for the channel to close;
	// exportPanic makes it panic.
	exportHold  chan struct{}
	exportIn    chan struct{}
	exportPanic bool
}

func (f *fakeTrace) Harness(context.Context) (trace.Harness, error) {
	f.harnessN++
	return f.harness, f.errHarness
}

func (f *fakeTrace) Gate(_ context.Context, name string) (trace.GateDrill, error) {
	f.gateAsked = append(f.gateAsked, name)
	return f.drill, f.errHarness
}

func (f *fakeTrace) Export(_ context.Context, ts string) ([]trace.Stored, error) {
	f.exportAsk = append(f.exportAsk, ts)
	if f.exportPanic {
		panic("boom")
	}
	if f.exportHold != nil {
		f.exportIn <- struct{}{}
		<-f.exportHold
	}
	return f.stored, f.exportErr
}

func (f *fakeTrace) Timeline(context.Context, string) ([]trace.Event, error) {
	return f.events, f.errTL
}

func (f *fakeTrace) OtelTraceID(context.Context, string) (string, error) {
	f.otelAsked = true
	return f.otel, f.errOtel
}

type fakePM struct {
	has    bool
	err    error
	draft  *postmortem.Draft
	list   []postmortem.Summary
	failAt string // Latest or List
}

func (f *fakePM) HasDraft(context.Context, int64) (bool, error) { return f.has, f.err }

func (f *fakePM) Latest(context.Context, int64) (*postmortem.Draft, error) {
	if f.failAt == "Latest" {
		return nil, errBoom
	}
	return f.draft, nil
}

func (f *fakePM) List(context.Context) ([]postmortem.Summary, error) {
	if f.failAt == "List" {
		return nil, errBoom
	}
	return f.list, nil
}

type fakeNames struct {
	names map[string]string
	asked []string
}

func (f *fakeNames) Names(_ context.Context, ids []string) map[string]string {
	f.asked = ids
	return f.names
}

// incRig is a rig whose incident page has fakes behind every read.
type incFx struct {
	*rig
	rem   *fakeRem
	use   *fakeUsage
	tr    *fakeTrace
	pm    *fakePM
	names *fakeNames
	logs  *bytes.Buffer
}

const goodTrace = "0123456789abcdef0123456789abcdef"

func newIncRig(t *testing.T, opts ...func(*Deps)) *incFx {
	t.Helper()
	fx := &incFx{rem: &fakeRem{}, use: &fakeUsage{}, tr: &fakeTrace{}, pm: &fakePM{}, names: &fakeNames{}, logs: &bytes.Buffer{}}
	fx.rig = newRig(t, append([]func(*Deps){func(d *Deps) {
		d.Remediations, d.Usage, d.Trace, d.Postmortems, d.Names = fx.rem, fx.use, fx.tr, fx.pm, fx.names
		d.Log = slog.New(slog.NewJSONHandler(fx.logs, nil))
	}}, opts...)...)
	fx.inc.detail = &incidents.Detail{Row: incidents.Row{ID: 7, Alertname: "HighLatency", CreatedAt: time.Unix(1_800_000_000, 0).UTC()}}
	return fx
}

func (r *rig) getAs(role, path string) (int, string) {
	r.t.Helper()
	tok, _ := r.signIn("u"+role+strconv.Itoa(len(r.users.byID)), role)
	rec := r.do(req{method: "GET", path: "/api/v1" + path, token: tok})
	return rec.Code, rec.Body.String()
}

func (fx *incFx) detail(t *testing.T) gen.IncidentDetail {
	t.Helper()
	code, body := fx.get("/incidents/7")
	if code != 200 {
		t.Fatal(code, body)
	}
	var d gen.IncidentDetail
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		t.Fatal(err, body)
	}
	return d
}

func TestGetIncidentNothingSet(t *testing.T) {
	fx := newIncRig(t)
	code, body := fx.get("/incidents/7")
	if code != 200 {
		t.Fatal(code, body)
	}
	for _, want := range []string{`"remediations":[]`, `"feedback":[]`, `"children":[]`, `"usage":[]`, `"changes":null`, `"slack":null`,
		`"trace_url":null`, `"parent_id":null`, `"headline":null`, `"cause":null`, `"cause_others":null`, `"rca":""`, `"has_postmortem":false`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing from %s", want, body)
		}
	}
	if fx.tr.otelAsked {
		t.Error("an incident with no thread has no trace to look up")
	}
}

func TestGetIncident(t *testing.T) {
	fx := newIncRig(t, func(d *Deps) {
		d.Prices = map[string]llm.Price{"heavy": {Input: 3, Output: 15}}
	})
	ch, th, ns, parent := "C1", "17.1", "shop", int64(3)
	fx.inc.detail = &incidents.Detail{
		Row:        incidents.Row{ID: 7, Alertname: "HighLatency", Namespace: &ns, Cluster: &ns, CreatedAt: time.Unix(1_800_000_000, 0).UTC()},
		Confidence: &ns, Channel: &ch, ThreadTs: &th, RCA: "*why*", ParentID: &parent,
	}
	u1, u2 := "U001", "U002"
	fx.rem.recs = []remediation.Record{
		{ID: 1, Action: "k8s_scale", Status: "rejected", Params: nil},
		{ID: 2, Action: "k8s_delete", Status: "succeeded", HasBackup: true, ApprovedBy: &u1, Params: map[string]any{"replicas": 3.0},
			Check: &remediation.CheckRecord{Status: "done", Verdict: &ns}},
	}
	fx.inc.fb = []incidents.FeedbackRow{{SlackUser: &u2, Outcome: &ns}, {Outcome: &ns}}
	fired := time.Unix(1_799_990_000, 0).UTC()
	fx.inc.detail.AlertStartedAt = &fired
	fx.inc.kids = []incidents.Child{{ID: 8, Alertname: "Kid", Subjects: []string{"a"}, AlertStartedAt: &fired}}
	fx.use.lines = []usage.Line{{Backend: "heavy", Model: "m", Calls: 2, Input: 1_000_000, Output: 100_000}, {Backend: "unknown", Model: "unknown", Calls: 1, Input: 5}}
	fx.pm.has, fx.tr.otel = true, goodTrace
	fx.names.names = map[string]string{"U001": "Ada"}
	d := fx.detail(t)
	if d.Slack == nil || d.Slack.Channel != "C1" || d.Slack.ThreadTs != "17.1" || *d.ParentId != 3 || d.Rca != "*why*" || !d.HasPostmortem || *d.Confidence != "shop" {
		t.Errorf("incident: %+v", d)
	}
	if fx.use.thread != "17.1" || strings.Join(fx.names.asked, ",") != "U001,U002" {
		t.Errorf("asked: thread %q names %v", fx.use.thread, fx.names.asked)
	}
	r0, r1 := d.Remediations[0], d.Remediations[1]
	if r0.Check != nil || r0.ApprovedBy != nil || r0.Params == nil || r1.ApprovedBy.Id != "U001" || *r1.ApprovedBy.Name != "Ada" ||
		!r1.HasBackup || r1.Params["replicas"] != 3.0 || r1.Check.Status != "done" {
		t.Errorf("remediations: %+v", d.Remediations)
	}
	if d.Feedback[0].From.Id != "U002" || d.Feedback[0].From.Name != nil || d.Feedback[1].From != nil {
		t.Errorf("feedback: %+v", d.Feedback)
	}
	if d.FiredAt == nil || !d.FiredAt.Equal(fired) || d.CreatedAt.Equal(fired) || d.Children[0].FiredAt == nil || !d.Children[0].FiredAt.Equal(fired) {
		t.Errorf("fired_at: %v %v", d.FiredAt, d.Children[0].FiredAt)
	}
	if len(d.Children) != 1 || d.Children[0].Subjects[0] != "a" {
		t.Errorf("children: %+v", d.Children)
	}
	if d.Usage[0].CostUsd == nil || *d.Usage[0].CostUsd != 4.5 || d.Usage[1].CostUsd != nil {
		t.Errorf("usage: %+v", d.Usage)
	}
}

func TestGetIncidentSlackNeedsBoth(t *testing.T) {
	fx := newIncRig(t)
	ch := "C1"
	fx.inc.detail.Channel = &ch
	if d := fx.detail(t); d.Slack != nil {
		t.Error("a channel without a thread")
	}
	fx.inc.detail.Channel, fx.inc.detail.ThreadTs = nil, &ch
	if d := fx.detail(t); d.Slack != nil {
		t.Error("a thread without a channel")
	}
}

func TestGetIncidentTraceURL(t *testing.T) {
	th := "17.1"
	for _, c := range []struct{ base, id, want string }{
		{"https://jaeger.example/", goodTrace, "https://jaeger.example/trace/" + goodTrace},
		{"https://jaeger.example///", goodTrace, "https://jaeger.example/trace/" + goodTrace},
		{"", goodTrace, ""},
		{"https://jaeger.example", "", ""},
		{"https://jaeger.example", goodTrace[:31], ""},
		{"https://jaeger.example", strings.ToUpper(goodTrace), ""},
		{"https://jaeger.example", goodTrace[:31] + "g", ""},
		{"https://jaeger.example", goodTrace + "/../x", ""},
	} {
		fx := newIncRig(t, func(d *Deps) { d.TracingURL = c.base })
		fx.inc.detail.ThreadTs = &th
		fx.tr.otel = c.id
		got := fx.detail(t).TraceUrl
		if (c.want == "") != (got == nil) || (got != nil && *got != c.want) {
			t.Errorf("%q %q: %v", c.base, c.id, got)
		}
	}
}

func TestGetIncidentChangesShapes(t *testing.T) {
	var golden []struct {
		Name     string          `json:"name"`
		Timeline json.RawMessage `json:"timeline"`
	}
	b, err := os.ReadFile("../changes/testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	var ts json.RawMessage // the TS agent's: the first case with a timeline and commits
	for _, g := range golden {
		if bytes.Contains(g.Timeline, []byte(`"commits":[{`)) || bytes.Contains(g.Timeline, []byte(`"commits": [`)) {
			ts = g.Timeline
			break
		}
	}
	if ts == nil {
		t.Fatal("no TS timeline with commits in the golden file")
	}
	goTL, _ := json.Marshal(changes.ChangeTimeline{Namespace: "apps", Changes: []changes.Change{{At: "2026-12-01T00:00:00Z", Kind: "restart", Workload: "Deployment/x"}}})

	fx := newIncRig(t)
	fx.inc.detail.Changes = ts
	c := fx.detail(t).Changes
	if c == nil || len(c.Changes) != 2 || c.Changes[0].Workload != "Deployment/orders-api" || *c.Changes[0].Revision != "5" ||
		c.Changes[0].Diff[0].Field != "api.env.TIMEOUT_MS" || len(c.Commits) != 1 || c.Commits[0].Sha != "abc1234def" || c.Commits[0].Author != "jdoe" ||
		c.Unread == nil || len(c.Unread) != 0 {
		t.Errorf("TS shape: %+v", c)
	}
	if c.Changes[1].Diff == nil || c.Changes[1].Revision == nil {
		t.Errorf("a change with no diff has an empty list: %+v", c.Changes[1])
	}

	fx.inc.detail.Changes = goTL // nil slices stored as null
	c = fx.detail(t).Changes
	if c == nil || len(c.Changes) != 1 || c.Changes[0].Revision != nil || c.Changes[0].Diff == nil || c.Commits == nil || c.Unread == nil {
		t.Errorf("Go shape: %+v", c)
	}

	fx.inc.detail.Changes = nil
	if c = fx.detail(t).Changes; c != nil {
		t.Errorf("NULL: %+v", c)
	}
	fx.inc.detail.Changes = json.RawMessage(`null`)
	if c = fx.detail(t).Changes; c != nil {
		t.Errorf("a JSON null: %+v", c)
	}

	for _, bad := range []string{`{"changes": "x"}`, `[]`, `"text"`, `{"changes":[{"diff":5}]}`} {
		fx.logs.Reset()
		fx.inc.detail.Changes = json.RawMessage(bad)
		c = fx.detail(t).Changes
		if c == nil || len(c.Changes) != 0 || len(c.Commits) != 0 || len(c.Unread) != 1 || c.Unread[0] != "the stored change timeline could not be read" {
			t.Errorf("%s: %+v", bad, c)
		}
		if !strings.Contains(fx.logs.String(), `"level":"WARN"`) || !strings.Contains(fx.logs.String(), `"incident":7`) {
			t.Errorf("%s: no warning: %s", bad, fx.logs.String())
		}
	}
}

func TestGetIncidentMissing(t *testing.T) {
	fx := newIncRig(t)
	fx.inc.detail = nil
	for _, p := range []string{"/incidents/7", "/incidents/7/harness"} {
		code, body := fx.getAs("developer", p)
		if code != 404 || !strings.Contains(body, `"not_found"`) {
			t.Errorf("%s: %d %s", p, code, body)
		}
	}
}

func TestGetIncidentPartFails(t *testing.T) {
	th := "17.1"
	for name, set := range map[string]func(fx *incFx){
		"detail":      func(fx *incFx) { fx.inc.failAt = "Detail" },
		"children":    func(fx *incFx) { fx.inc.failAt = "Children" },
		"feedback":    func(fx *incFx) { fx.inc.failAt = "FeedbackOf" },
		"remediation": func(fx *incFx) { fx.rem.err = errBoom },
		"usage":       func(fx *incFx) { fx.use.err = errBoom },
		"postmortem":  func(fx *incFx) { fx.pm.err = errBoom },
		"trace id":    func(fx *incFx) { fx.tr.errOtel = errBoom },
	} {
		fx := newIncRig(t)
		fx.inc.detail.ThreadTs = &th
		set(fx)
		code, body := fx.get("/incidents/7")
		if code != 503 || !strings.Contains(body, `"unavailable"`) || strings.Contains(body, "boom") {
			t.Errorf("%s: %d %s", name, code, body)
		}
		if !strings.Contains(fx.logs.String(), "boom") {
			t.Errorf("%s: not logged", name)
		}
	}
}

func TestGetIncidentHarness(t *testing.T) {
	fx := newIncRig(t)
	code, body := fx.getAs("developer", "/incidents/7/harness")
	if code != 200 || strings.TrimSpace(body) != `{"items":[]}` {
		t.Fatalf("no thread: %d %s", code, body)
	}
	th, name, first, size, ms := "17.1", "k8s_get", "line one", 28, 12.5
	fx.inc.detail.ThreadTs = &th
	fx.tr.events = []trace.Event{{ID: 4, Run: "sub-1", Kind: "tool", Name: &name, FirstLine: &first, Size: &size, Ms: &ms, CreatedAt: time.Unix(5, 0).UTC()}}
	code, body = fx.getAs("developer", "/incidents/7/harness")
	var out struct{ Items []gen.HarnessEvent }
	if err := json.Unmarshal([]byte(body), &out); err != nil || code != 200 || len(out.Items) != 1 {
		t.Fatal(code, body, err)
	}
	if e := out.Items[0]; e.Id != 4 || e.Run != "sub-1" || *e.Name != "k8s_get" || *e.FirstLine != "line one" || *e.Size != 28 || *e.Ms != 12.5 || e.Outcome != nil {
		t.Errorf("%+v", e)
	}
	if c, _ := fx.get("/incidents/7/harness"); c != 403 {
		t.Errorf("read_only: %d", c)
	}
	fx.tr.errTL = errors.New("boom")
	if c, b := fx.getAs("developer", "/incidents/7/harness"); c != 503 {
		t.Errorf("%d %s", c, b)
	}
}

func TestGetIncidentHeadlineCauseAndOthers(t *testing.T) {
	fx := newIncRig(t)
	hl, n := "shop answers 5xx", 3
	fx.inc.detail.Headline, fx.inc.detail.Cause, fx.inc.detail.CauseOthers = &hl, &incidents.CauseRef{ID: 9, Label: "bad deploy"}, &n
	d := fx.detail(t)
	if *d.Headline != hl || d.Cause == nil || d.Cause.Id != 9 || d.Cause.Label != "bad deploy" || *d.CauseOthers != 3 {
		t.Errorf("%+v", d)
	}
}
