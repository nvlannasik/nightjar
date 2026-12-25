package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/investigation/memory"
	"github.com/nvlannasik/nightjar/internal/agent/slackapp"
)

type askCall struct{ channel, thread, by, text string }

type fakeAsker struct {
	mu          sync.Mutex
	calls       []askCall
	got         slackapp.Asked
	err         error
	retry       time.Duration
	answering   map[string]bool
	onAnswering func()
}

func (f *fakeAsker) Ask(_ context.Context, channel, thread, by, text string) (slackapp.Asked, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, askCall{channel, thread, by, text})
	return f.got, f.err
}

func (f *fakeAsker) AskRetryAfter(string) time.Duration { return f.retry }
func (f *fakeAsker) Answering(th string) bool {
	if f.onAnswering != nil {
		f.onAnswering()
	}
	return f.answering[th]
}

const askTS = "1800000100.000100"

func askRig(t *testing.T, f *fakeAsker) *rig {
	t.Helper()
	r := newRig(t, withConversations(memory.New(nil)), func(d *Deps) {
		if f != nil {
			d.Asker = func() ThreadAsker { return f }
		}
	})
	r.inc.channels = map[string]string{askTS: "C1"}
	return r
}

func (r *rig) askAs(token, csrf, ts, body string) (int, string) {
	r.t.Helper()
	rec := r.do(req{method: "POST", path: "/api/v1/threads/" + ts + "/messages", body: body, token: token, csrf: csrf})
	return rec.Code, rec.Body.String()
}

func TestAskThreadIsADeveloperOperationWithCSRF(t *testing.T) {
	f := &fakeAsker{got: slackapp.Queued}
	r := askRig(t, f)
	if minRole["askThread"] != RoleDeveloper {
		t.Fatalf("minRole = %q", minRole["askThread"])
	}
	tok, csrf := r.signIn("rita", "read_only")
	if code, _ := r.askAs(tok, csrf, askTS, `{"text":"hi"}`); code != 403 {
		t.Errorf("read_only: %d", code)
	}
	if code, _ := r.askAs("", "", askTS, `{"text":"hi"}`); code != 401 {
		t.Errorf("no session: %d", code)
	}
	tok, csrf = r.signIn("dev", "developer")
	if code, body := r.askAs(tok, "", askTS, `{"text":"hi"}`); code != 403 || !strings.Contains(body, `"csrf"`) {
		t.Errorf("no CSRF: %d %s", code, body)
	}
	if len(f.calls) != 0 {
		t.Fatalf("a refused request reached the agent: %v", f.calls)
	}
	for _, role := range []string{"developer", "admin"} {
		tok, csrf := r.signIn("u-"+role, role)
		if code, body := r.askAs(tok, csrf, askTS, `{"text":"hi"}`); code != 202 || strings.TrimSpace(body) != `{"status":"queued"}` {
			t.Errorf("%s: %d %s", role, code, body)
		}
	}
}

func TestAskThreadTrimsAndHandsOverTheDashboardUserAndLogsNoText(t *testing.T) {
	f := &fakeAsker{got: slackapp.Queued}
	r := askRig(t, f)
	tok, csrf := r.signIn("alice", "developer")
	text := "  why is <b>checkout</b> slow?\n\tsecond line \n"
	body := `{"text":` + jsonString(text) + `}`
	if code, b := r.askAs(tok, csrf, askTS, body); code != 202 {
		t.Fatal(code, b)
	}
	want := askCall{"C1", askTS, "dashboard:alice", "why is <b>checkout</b> slow?\n\tsecond line"}
	if len(f.calls) != 1 || f.calls[0] != want {
		t.Fatalf("calls %+v, want %+v", f.calls, want)
	}
	var lines []string
	for _, l := range strings.Split(r.logs.String(), "\n") {
		if strings.Contains(l, "[audit] dashboard question") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("%d audit lines:\n%s", len(lines), r.logs.String())
	}
	for _, must := range []string{`"thread":"` + askTS + `"`, `"by":"dashboard:alice"`, `"outcome":"queued"`, `"address"`} {
		if !strings.Contains(lines[0], must) {
			t.Errorf("%s lacks %s", lines[0], must)
		}
	}
	if strings.Contains(r.logs.String(), "checkout") {
		t.Errorf("the question's text is in the log:\n%s", r.logs.String())
	}
}

func jsonString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	return `"` + r.Replace(s) + `"`
}

func TestAskThreadTextRules(t *testing.T) {
	f := &fakeAsker{got: slackapp.Queued}
	r := askRig(t, f)
	tok, csrf := r.signIn("alice", "developer")
	for name, c := range map[string]struct {
		body string
		code int
	}{
		"empty":            {`{"text":""}`, 422},
		"blanks":           {`{"text":" \n\t "}`, 422},
		"no body":          {`{}`, 422},
		"4000 runes":       {`{"text":"` + strings.Repeat("é", 4000) + `"}`, 202},
		"4001 runes":       {`{"text":"` + strings.Repeat("é", 4001) + `"}`, 422},
		"a NUL":            {`{"text":"a\u0000b"}`, 422},
		"an escape":        {`{"text":"a\u001b[31mb"}`, 422},
		"a DEL":            {`{"text":"a\u007fb"}`, 422},
		"a line and a tab": {`{"text":"a\r\n\tb"}`, 202},
	} {
		code, body := r.askAs(tok, csrf, askTS, c.body)
		if code != c.code || (code == 422 && !strings.Contains(body, `"invalid_text"`)) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if len(f.calls) != 2 {
		t.Errorf("%d reached the agent, want the two good ones", len(f.calls))
	}
	// 422 comes before 404
	if code, _ := r.askAs(tok, csrf, "not-a-ts", `{"text":""}`); code != 422 {
		t.Errorf("empty text on a bad thread: %d", code)
	}
}

func TestAskThreadKnowsAThreadByItsIncidentOrItsMemoryOrNotAtAll(t *testing.T) {
	f := &fakeAsker{got: slackapp.Queued}
	m := memory.New(nil)
	r := newRig(t, withConversations(m), func(d *Deps) { d.Asker = func() ThreadAsker { return f } })
	_ = m.SetChannel(context.Background(), "200.1", "C-held")
	r.inc.channels = map[string]string{"100.1": "C-inc", "200.1": "C-inc-wins"}
	tok, csrf := r.signIn("alice", "developer")
	for ts, want := range map[string]string{"100.1": "C-inc", "200.1": "C-inc-wins"} {
		if code, b := r.askAs(tok, csrf, ts, `{"text":"hi"}`); code != 202 {
			t.Fatal(code, b)
		}
		if got := f.calls[len(f.calls)-1].channel; got != want {
			t.Errorf("%s: channel %q, want %q", ts, got, want)
		}
	}
	r.inc.channels = nil
	if code, _ := r.askAs(tok, csrf, "200.1", `{"text":"hi"}`); code != 202 || f.calls[len(f.calls)-1].channel != "C-held" {
		t.Errorf("a thread held in memory: %d %+v", code, f.calls[len(f.calls)-1])
	}
	n := len(f.calls)
	for _, ts := range []string{"300.1", "not-a-ts", "1.2.3", "../x"} {
		if code, body := r.askAs(tok, csrf, ts, `{"text":"hi"}`); code != 404 || !strings.Contains(body, "not_found") {
			t.Errorf("%s: %d %s", ts, code, body)
		}
	}
	if len(f.calls) != n {
		t.Error("an unknown thread reached the agent")
	}
	f.got = slackapp.Unknown
	if code, _ := r.askAs(tok, csrf, "100.1", `{"text":"hi"}`); code != 404 {
		t.Errorf("the agent says unknown: %d", code)
	}
}

func TestAskThreadRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		got  slackapp.Asked
		err  error
		code int
		want string
	}{
		{"busy", slackapp.Busy, nil, 409, "busy"},
		{"throttled", slackapp.Throttled, nil, 429, "throttled"},
		{"stopping", slackapp.Stopping, nil, 503, "stopping"},
		{"slack refused", 0, errors.New("slack: channel_not_found xoxb-secret"), 503, "unavailable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := askRig(t, &fakeAsker{got: c.got, err: c.err, retry: 90*time.Second + time.Millisecond})
			tok, csrf := r.signIn("alice", "developer")
			rec := r.do(req{method: "POST", path: "/api/v1/threads/" + askTS + "/messages", body: `{"text":"hi"}`, token: tok, csrf: csrf})
			if rec.Code != c.code || !strings.Contains(rec.Body.String(), `"code":"`+c.want+`"`) {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "xoxb") {
				t.Error("an error text reached the caller")
			}
			if ra := rec.Header().Get("Retry-After"); (c.code == 429) != (ra != "") || (c.code == 429 && ra != "91") {
				t.Errorf("Retry-After %q", ra)
			}
		})
	}
	r := askRig(t, nil) // no Slack app
	tok, csrf := r.signIn("alice", "developer")
	if code, body := r.askAs(tok, csrf, askTS, `{"text":"hi"}`); code != 503 {
		t.Errorf("no app: %d %s", code, body)
	}
	r = askRig(t, &fakeAsker{got: slackapp.Queued})
	r.inc.failAt = "ThreadChannel"
	tok, csrf = r.signIn("alice", "developer")
	if code, _ := r.askAs(tok, csrf, askTS, `{"text":"hi"}`); code != 503 {
		t.Errorf("the incident store is down: %d", code)
	}
}

func TestAThreadSaysWhetherAQuestionIsOpenInIt(t *testing.T) {
	m := memory.New(nil)
	appendAll(t, m, askTS, user("alert"))
	f := &fakeAsker{answering: map[string]bool{askTS: true, "9.9": true}}
	r := newRig(t, withConversations(m), func(d *Deps) { d.Asker = func() ThreadAsker { return f } })
	for ts, want := range map[string]bool{askTS: true, "1800000200.000100": false, "9.9": true} { // the last holds no memory yet
		code, body := r.getDev("/memory/threads/" + ts)
		if code != 200 {
			t.Fatal(code, body)
		}
		if got := decode[gen.GetThread200JSONResponse](t, body); got.Answering != want || !strings.Contains(body, `"answering":`+map[bool]string{true: "true", false: "false"}[want]) {
			t.Errorf("%s: %s", ts, body)
		}
	}
	r = newRig(t, withConversations(m)) // no Slack app: nothing is open
	if _, body := r.getDev("/memory/threads/" + askTS); !strings.Contains(body, `"answering":false`) {
		t.Errorf("%s", body)
	}
}

// A request whose time ran out does not know whether the question was posted: the audit line says so.
func TestAskThreadWhoseTimeRanOutIsLoggedUnknown(t *testing.T) {
	r := askRig(t, &fakeAsker{err: context.DeadlineExceeded})
	tok, csrf := r.signIn("alice", "developer")
	if code, body := r.askAs(tok, csrf, askTS, `{"text":"hi"}`); code != 503 || !strings.Contains(body, `"unavailable"`) {
		t.Fatal(code, body)
	}
	if !strings.Contains(r.logs.String(), `"outcome":"unknown"`) || strings.Contains(r.logs.String(), `"outcome":"failed"`) {
		t.Errorf("%s", r.logs.String())
	}
}

// answering is read before the messages: a turn that ends between the two reads then shows its answer with
// answering still true, never "ended without an answer".
func TestGetThreadReadsAnsweringBeforeTheMessages(t *testing.T) {
	f := &fakeAsker{}
	m := memory.New(nil)
	appendAll(t, m, askTS, user("alert"))
	var order []string
	f.onAnswering = func() { order = append(order, "answering") }
	r := newRig(t, withConversations(orderConv{m, func() { order = append(order, "messages") }}), func(d *Deps) { d.Asker = func() ThreadAsker { return f } })
	if code, body := r.getDev("/memory/threads/" + askTS); code != 200 {
		t.Fatal(code, body)
	}
	if strings.Join(order, " ") != "answering messages" {
		t.Errorf("read order %v", order)
	}
}

type orderConv struct {
	ConversationReader
	f func()
}

func (o orderConv) Inspect(ctx context.Context, th string) (*memory.ThreadMemory, error) {
	o.f()
	return o.ConversationReader.Inspect(ctx, th)
}
