package approval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sync"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/intake"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	"github.com/nvlannasik/nightjar/internal/agent/remediation/gates"
	"github.com/nvlannasik/nightjar/internal/agent/slack/blocks"
	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/slackx"
)

// testdata/flow_golden.json is what the REAL TS RemediationFlow (maybeProposeRemediation,
// handleRemediationAction, the verification poller's tick) did over fakes: every Slack call, note, gate,
// card record, schedule, execute and reject. 49 scenarios (a scratch generator, never committed); never
// edited by hand. A scenario's `in` scripts the fake Remediation and the config.

type flowCase struct {
	Kind, Name string
	In         json.RawMessage
	Log        json.RawMessage
}

type scenario struct {
	Approvers, Oncall []string
	Strict            bool
	ThreadCluster     *string
	Outcome           *struct {
		Refused  *string
		ID       int64
		Proposal gates.Proposal
		Dry      string `json:"dryRunSummary"`
		GitOps   *struct {
			Path, ValuesKey string
			HelmRelease     struct{ Name, Namespace string }
		}
	}
	Rca           string
	UserRequested bool
	Offer         *string
	Incident      *int64
	HasIncident   bool
	ProposeThrows bool
	NoTs          bool
	FailMethod    string
	// click
	Approve                 bool
	Value                   *string
	RejectText              string
	Exec                    *execScript
	ExecThrows, SchedThrows bool
	Body                    struct {
		User, Channel struct{ ID string }
		Message       struct {
			Ts       string
			ThreadTs string `json:"thread_ts"`
		}
	}
	// tick
	Due    []remediation.Post `json:"-"`
	DueRaw []struct {
		Channel, Text string
		ThreadTs      string `json:"threadTs"`
	} `json:"due"`
	Expired []expired
}

type execScript struct {
	Text       string
	Target     *remediation.Target
	AwaitApply *struct{ Target remediation.Target }
	Backup     json.RawMessage
	Cluster    string
}

type expired struct {
	ID                    int64
	Channel, Ts, ThreadTs *string
	Summary               string
}

// fakeRem scripts remediation.Remediator's Slack-facing half and logs what the flow asked of it.
type fakeRem struct {
	mu       sync.Mutex
	s        *scenario
	proposes []any
	execs    []any
	rejects  []any
	sched    []any
	gate     func() // runs inside Execute and Reject, to cut a turn mid-way
	// optional scripts that win over the scenario's
	card func() remediation.Outcome
	exec func() remediation.ExecResult
	due  func() remediation.Tick
}

func (f *fakeRem) Propose(_ context.Context, inc *int64, labels map[string]string, rca string, o remediation.ProposeOptions) (remediation.Outcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var offer any
	if o.Offer != "" {
		offer = o.Offer
	}
	var incident any
	if inc != nil {
		incident = *inc
	}
	f.proposes = append(f.proposes, []any{incident, labels, rca, map[string]any{"userRequested": o.UserRequested, "threadId": o.Thread, "offer": offer}})
	if f.s.ProposeThrows {
		return nil, errors.New("llm boom")
	}
	if f.card != nil {
		return f.card(), nil
	}
	oc := f.s.Outcome
	switch {
	case oc == nil:
		return nil, nil
	case oc.Refused != nil:
		return remediation.Refused{Reason: *oc.Refused}, nil
	}
	c := remediation.Card{ID: oc.ID, Proposal: oc.Proposal, DryRunSummary: oc.Dry}
	if oc.GitOps != nil {
		c.GitOps = &remediation.GitOpsCard{Path: oc.GitOps.Path, ValuesKey: oc.GitOps.ValuesKey, HelmRelease: sqsgitops.HelmRef{Name: oc.GitOps.HelmRelease.Name, Namespace: oc.GitOps.HelmRelease.Namespace}}
	}
	return c, nil
}

func (f *fakeRem) Execute(_ context.Context, id int64, by string) (remediation.ExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, []any{id, by})
	if f.gate != nil {
		f.gate()
	}
	if f.s.ExecThrows {
		return remediation.ExecResult{}, errors.New("claim failed")
	}
	if f.exec != nil {
		return f.exec(), nil
	}
	e := f.s.Exec
	if e == nil {
		return remediation.ExecResult{}, nil
	}
	r := remediation.ExecResult{Text: e.Text, Target: e.Target, Cluster: e.Cluster}
	if e.AwaitApply != nil {
		r.AwaitApply = &remediation.ApplyWatch{Target: e.AwaitApply.Target}
	}
	if len(e.Backup) > 0 {
		var buf bytes.Buffer
		_ = json.Indent(&buf, e.Backup, "", "  ")
		r.BackupJSON = buf.String()
	}
	return r, nil
}

func (f *fakeRem) Reject(_ context.Context, id int64, by string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rejects = append(f.rejects, []any{id, by})
	if f.gate != nil {
		f.gate()
	}
	return f.s.RejectText, nil
}

func (f *fakeRem) ScheduleCheck(_ context.Context, id int64, channel, thread string, t remediation.Target, cluster string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var cl any
	if cluster != "" {
		cl = cluster
	}
	f.sched = append(f.sched, []any{"check", id, channel, thread, t, cl})
}

func (f *fakeRem) ScheduleAwaiting(_ context.Context, id int64, channel, thread string, a remediation.ApplyWatch) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sched = append(f.sched, []any{"await", id, channel, thread, a.Target.Name})
}

func (f *fakeRem) RunDueChecks(context.Context) remediation.Tick {
	if f.due != nil {
		return f.due()
	}
	t := remediation.Tick{Posts: f.s.Due}
	for _, e := range f.s.Expired {
		c := remediation.ExpiredCard{ID: e.ID, Summary: e.Summary}
		c.Channel, c.TS, c.ThreadTS = deref(e.Channel), deref(e.Ts), deref(e.ThreadTs)
		t.Expired = append(t.Expired, c)
	}
	return t
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

type recGates struct {
	mu    sync.Mutex
	calls []any
}

func (g *recGates) Gate(_ context.Context, thread, name, outcome, detail string, _ map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, []any{thread, name, outcome, detail})
}

type recCards struct {
	mu    sync.Mutex
	calls []any
}

func (c *recCards) Place(context.Context, int64) (string, string, string, error) {
	return "", "", "", nil
}

func (c *recCards) RecordCard(_ context.Context, id int64, channel, ts, thread string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, []any{id, channel, ts, thread})
}

type recNotes struct {
	mu    sync.Mutex
	calls []any
}

func (n *recNotes) note(_ context.Context, thread, note string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, []any{thread, note})
}

// rig is a Flow over the fakes.
type rig struct {
	flow  *Flow
	slack *slackx.Fake
	rem   *fakeRem
	gates *recGates
	cards *recCards
	notes *recNotes
}

func newRig(s *scenario) *rig {
	r := &rig{slack: &slackx.Fake{}, rem: &fakeRem{s: s}, gates: &recGates{}, cards: &recCards{}, notes: &recNotes{}}
	r.flow = &Flow{Remediation: r.rem, Poster: r.slack, Cards: r.cards, Gates: r.gates, Note: r.notes.note, Approvers: ApproversOf(s.Approvers, s.Oncall)}
	if s.Strict {
		cl := ""
		if s.ThreadCluster != nil {
			cl = *s.ThreadCluster
		}
		r.flow.ThreadCluster = func(context.Context, string) string { return cl }
	}
	if s.NoTs {
		r.flow.Poster = noTS{r.slack}
	}
	if s.FailMethod != "" {
		m := map[string]string{"postMessage": slackx.MethodPost, "update": slackx.MethodUpdate}[s.FailMethod]
		r.slack.FailNext(m, "boom", 1)
	}
	return r
}

// log is what the Go run did, in the shape the TS generator logged it.
func (r *rig) log() map[string]any {
	calls := []any{}
	names := map[string]string{slackx.MethodPost: "postMessage", slackx.MethodUpdate: "update", slackx.MethodEphem: "postEphemeral"}
	for _, c := range r.slack.Calls() {
		m := map[string]any{"method": names[c.Method], "channel": c.Channel, "thread_ts": nil, "ts": nil, "user": nil, "text": c.Text, "blocks": nil}
		if c.ThreadTS != "" {
			m["thread_ts"] = c.ThreadTS
		}
		if c.Method == slackx.MethodUpdate {
			m["ts"] = c.TS
		}
		if c.User != "" {
			m["user"] = c.User
		}
		if c.Blocks != "" {
			m["blocks"] = c.Blocks
		}
		calls = append(calls, m)
	}
	nz := func(v []any) []any {
		if v == nil {
			return []any{}
		}
		return v
	}
	return map[string]any{"calls": calls, "notes": nz(r.notes.calls), "gates": nz(r.gates.calls), "cards": nz(r.cards.calls), "sched": nz(r.rem.sched),
		"exec": nz(r.rem.execs), "reject": nz(r.rem.rejects), "propose": nz(r.rem.proposes)}
}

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

// normalise reduces the TS log to what the Go fakes can name: an apply-watch is its workload's name (the
// expectation is the remediation package's own, pinned in its golden).
func normalise(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	// TS's fake Slack threw `slack boom`; the Go Fake's refusal reads `slack: boom`. The card ts is the fake's.
	m, _ := asAny(t, json.RawMessage(bytes.ReplaceAll(raw, []byte("`slack boom`"), []byte("`slack: boom`")))).(map[string]any)
	maskCardTS(m)
	sched, _ := m["sched"].([]any)
	for _, s := range sched {
		row := s.([]any)
		if row[0] == "await" {
			row[4] = row[4].(map[string]any)["target"].(map[string]any)["name"]
		}
	}
	return m
}

func maskCardTS(m map[string]any) {
	cards, _ := m["cards"].([]any)
	for _, c := range cards {
		c.([]any)[2] = "ts"
	}
}

func loadFlow(t *testing.T) []flowCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/flow_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct{ Cases []flowCase }
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g.Cases
}

func (c flowCase) scenario(t *testing.T) *scenario {
	t.Helper()
	var s scenario
	if err := json.Unmarshal(c.In, &s); err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(c.In, &raw)
	_, s.HasIncident = raw["incident"]
	for _, d := range s.DueRaw {
		s.Due = append(s.Due, remediation.Post{Channel: d.Channel, ThreadTS: d.ThreadTs, Text: d.Text})
	}
	return &s
}

func TestFlowEqualsTS(t *testing.T) {
	cases := loadFlow(t)
	if len(cases) != 49 {
		t.Fatalf("golden has %d cases, want 49: the set was changed or truncated", len(cases))
	}
	kinds := map[string]int{}
	for _, c := range cases {
		kinds[c.Kind]++
		t.Run(c.Kind+"/"+c.Name, func(t *testing.T) {
			s := c.scenario(t)
			r := newRig(s)
			ctx := context.Background()
			switch c.Kind {
			case "propose":
				incident := int64(42)
				var inc *int64 = &incident
				if s.HasIncident && s.Incident == nil {
					inc = nil
				}
				offer := ""
				if s.Offer != nil {
					offer = *s.Offer
				}
				r.flow.propose(ctx, "C1", "1.1", inc, map[string]string{"alertname": "A"}, orStr(s.Rca, "rca"), remediation.ProposeOptions{UserRequested: s.UserRequested, Thread: "1.1", Offer: offer})
			case "click":
				id := blocksID(s.Approve)
				r.flow.OnAction(ctx, slackx.Action{ID: id, Value: deref(s.Value), User: s.Body.User.ID, Channel: s.Body.Channel.ID, TS: s.Body.Message.Ts, ThreadTS: s.Body.Message.ThreadTs})
			case "tick":
				r.flow.Tick(ctx)
			}
			gotLog := asAny(t, r.log()).(map[string]any)
			maskCardTS(gotLog)
			want, got := normalise(t, c.Log), gotLog
			if !reflect.DeepEqual(want, got) {
				t.Errorf("differs from TS\n got  %s\n want %s", mustJSON(got), mustJSON(want))
			}
		})
	}
	if kinds["propose"] != 21 || kinds["click"] != 23 || kinds["tick"] != 5 {
		t.Errorf("kinds = %v, want 21 propose, 23 click, 5 tick", kinds)
	}
}

func orStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

var _ intake.Proposer = (*Flow)(nil)

func blocksID(approve bool) string {
	if approve {
		return blocks.ApproveRemediation
	}
	return blocks.RejectRemediation
}

// noTS is a Slack whose postMessage answers without a ts (TS: `{}`).
type noTS struct{ *slackx.Fake }

func (n noTS) Post(ctx context.Context, m slackx.Message) (string, error) {
	_, err := n.Fake.Post(ctx, m)
	return "", err
}

// The dashboard's half of the interface: the Slack flow never calls it.
func (f *fakeRem) Claim(context.Context, int64, string) (remediation.ClaimResult, error) {
	return remediation.ClaimResult{}, nil
}
func (f *fakeRem) Run(context.Context, int64, string, remediation.ClaimResult) remediation.ExecResult {
	return remediation.ExecResult{}
}
func (f *fakeRem) Decline(context.Context, int64, string) (string, remediation.ClaimKind, error) {
	return "", remediation.ClaimNone, nil
}
func (f *fakeRem) Lapsed(context.Context, int64) (bool, error) { return false, nil }
