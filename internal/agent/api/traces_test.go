package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/trace"
)

const tsOne = "1700000000.000100"

func stored(thread, kind, payload string) trace.Stored {
	n := "tool-" + kind
	return trace.Stored{ThreadTs: thread, Seq: 1, Kind: kind, Name: &n, Payload: map[string]json.RawMessage{"p": json.RawMessage(payload)},
		CreatedAt: time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)}
}

func traceRig(t *testing.T) (*rig, *fakeTrace) {
	t.Helper()
	ft := &fakeTrace{}
	r := newRig(t, func(d *Deps) { d.Trace = ft })
	return r, ft
}

func TestGetTraceIsTheStoredEventsWholeAndTheTopLevelIncidentsFeedback(t *testing.T) {
	r, ft := traceRig(t)
	ft.stored = []trace.Stored{stored(tsOne, "start", `{"big":12345678901234567890,"z":1,"a":[1.0]}`), stored(tsOne+"/sub-1", "tool", `"x"`)}
	r.inc.byThread = map[string]incidents.ThreadIncident{tsOne: {ID: 42, Alertname: "Crash"}}
	r.inc.fb = []incidents.FeedbackRow{{ConfirmedRootCause: ptr("bad config"), ActionTaken: ptr("rolled back"), Outcome: ptr("resolved")}, {}}
	code, body := r.getDev("/traces/" + tsOne)
	if code != 200 {
		t.Fatal(code, body)
	}
	if !strings.Contains(body, `"big":12345678901234567890`) || !strings.Contains(body, `"a":[1.0]`) {
		t.Errorf("the payload is not re-formatted: %s", body)
	}
	tr := decode[gen.Trace](t, body)
	if tr.ThreadTs != tsOne || len(tr.Events) != 2 || tr.Events[1].ThreadTs != tsOne+"/sub-1" || tr.Events[0].Kind != "start" || tr.Events[0].Name == nil || tr.Events[0].Seq != 1 {
		t.Errorf("%+v", tr)
	}
	if len(tr.Feedback) != 2 || *tr.Feedback[0].ConfirmedRootCause != "bad config" || tr.Feedback[1].Outcome != nil {
		t.Errorf("%+v", tr.Feedback)
	}
	if len(r.inc.fbAsk) != 1 || r.inc.fbAsk[0] != 42 {
		t.Errorf("feedback is the incident's the thread is about: %v", r.inc.fbAsk)
	}
	if len(ft.exportAsk) != 1 || ft.exportAsk[0] != tsOne {
		t.Error(ft.exportAsk)
	}
}

func TestGetTraceAThreadWithoutAnIncidentHasNoFeedbackAndIsNotA404(t *testing.T) {
	r, ft := traceRig(t)
	ft.stored = []trace.Stored{stored(tsOne, "start", `{}`)}
	code, body := r.getDev("/traces/" + tsOne)
	if code != 200 || !strings.Contains(body, `"feedback":[]`) || len(r.inc.fbAsk) != 0 {
		t.Fatal(code, body, r.inc.fbAsk)
	}
}

func TestGetTraceUnknownAndMalformedThreadsAreA404(t *testing.T) {
	r, ft := traceRig(t)
	if code, body := r.getDev("/traces/" + tsOne); code != 404 || !strings.Contains(body, "not_found") {
		t.Error(code, body) // no events recorded
	}
	ft.exportAsk = nil
	for _, bad := range []string{"abc", "1700000000", "1700000000.0001/sub-1", "..%2Fx", "1700000000.000100%00", "17000000000000.1"} {
		if code, _ := r.getDev("/traces/" + bad); code != 404 {
			t.Errorf("%s: %d", bad, code)
		}
	}
	if len(ft.exportAsk) != 0 {
		t.Errorf("a malformed thread reached the store: %v", ft.exportAsk)
	}
}

func TestGetTraceTooLargeIs413AndAFailureIs503(t *testing.T) {
	r, ft := traceRig(t)
	ft.exportErr = trace.ErrTooLarge
	code, body := r.getDev("/traces/" + tsOne)
	if code != 413 || !strings.Contains(body, "trace_too_large") {
		t.Error(code, body)
	}
	ft.exportErr = errBoom
	if code, body := r.getDev("/traces/" + tsOne); code != 503 || strings.Contains(body, "boom") {
		t.Error(code, body)
	}
	ft.exportErr, ft.stored = nil, []trace.Stored{stored(tsOne, "start", `{}`)}
	r.inc.failAt = "ThreadIncidents"
	if code, _ := r.getDev("/traces/" + tsOne); code != 503 {
		t.Error("a feedback that cannot be read is not an empty list:", code)
	}
	r.inc.failAt, r.inc.byThread = "FeedbackOf", map[string]incidents.ThreadIncident{tsOne: {ID: 1}}
	if code, _ := r.getDev("/traces/" + tsOne); code != 503 {
		t.Error(code)
	}
}

func TestGetTraceLogsWhoExportedWhichThread(t *testing.T) {
	r, ft := traceRig(t)
	ft.stored = []trace.Stored{stored(tsOne, "start", `{}`), stored(tsOne, "end", `{}`)}
	tok, _ := r.signIn("dev", "developer") // the first user: id 1
	if rec := r.do(req{method: "GET", path: "/api/v1/traces/" + tsOne, token: tok}); rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body.String())
	}
	var line struct {
		Level, Msg string
		ActorID    int64  `json:"actor_id"`
		Thread     string `json:"thread_ts"`
		Events     int    `json:"events"`
	}
	found := false
	for _, ln := range strings.Split(strings.TrimSpace(r.logs.String()), "\n") {
		if json.Unmarshal([]byte(ln), &line) == nil && strings.Contains(line.Msg, "trace exported") {
			found = true
			if line.Level != "INFO" || line.ActorID != 1 || line.Thread != tsOne || line.Events != 2 {
				t.Errorf("%+v", line)
			}
		}
	}
	if !found {
		t.Error("no log line:\n" + r.logs.String())
	}
}

func TestGetTraceHasMoreTimeThanTenSeconds(t *testing.T) {
	if got := budgetOf("getTrace"); got < 20*time.Second {
		t.Errorf("a 16 MB read and its encoding get %s", got)
	}
}

func TestOneTraceExportAtATimeTheSecondIsBusyAndTheSlotComesBack(t *testing.T) {
	r, ft := traceRig(t)
	ft.stored = []trace.Stored{stored(tsOne, "start", `{}`)}
	ft.exportHold, ft.exportIn = make(chan struct{}), make(chan struct{}, 1)
	first := make(chan [2]any)
	go func() { code, body := r.getDev("/traces/" + tsOne); first <- [2]any{code, body} }()
	<-ft.exportIn
	tok, _ := r.signIn("dev-two", "developer")
	rec := r.do(req{method: "GET", path: "/api/v1/traces/" + tsOne, token: tok})
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"busy"`) || rec.Header().Get("Retry-After") == "" {
		t.Errorf("second: %d %s %v", rec.Code, rec.Body.String(), rec.Header())
	}
	if !strings.Contains(r.logs.String(), "trace export refused, another is running") || !strings.Contains(r.logs.String(), "thread_ts") {
		t.Errorf("busy is logged with the user and the thread: %s", r.logs.String())
	}
	close(ft.exportHold)
	if got := <-first; got[0] != 200 {
		t.Errorf("first: %v", got)
	}
	ft.exportHold = nil
	if code, body := r.getDev("/traces/" + tsOne); code != 200 {
		t.Errorf("third: %d %s", code, body)
	}
}

func TestATraceExportThatPanicsKeepsNoSlot(t *testing.T) {
	r, ft := traceRig(t)
	ft.stored = []trace.Stored{stored(tsOne, "start", `{}`)}
	ft.exportPanic = true
	if code, _ := r.getDev("/traces/" + tsOne); code != 500 {
		t.Fatal(code)
	}
	ft.exportPanic = false
	if code, body := r.getDev("/traces/" + tsOne); code != 200 {
		t.Errorf("after the panic: %d %s", code, body)
	}
}

func TestATooLargeTraceIsLoggedAndTheFeedbackIsReadBeforeThePayloads(t *testing.T) {
	r, ft := traceRig(t)
	ft.exportErr = trace.ErrTooLarge
	if code, _ := r.getDev("/traces/" + tsOne); code != 413 || !strings.Contains(r.logs.String(), "trace export refused, too large") {
		t.Errorf("%d %s", code, r.logs.String())
	}
	ft.exportErr, r.inc.failAt = nil, "ThreadIncidents"
	ft.exportAsk = nil
	if code, _ := r.getDev("/traces/" + tsOne); code != 503 || len(ft.exportAsk) != 0 {
		t.Errorf("a failed feedback read must not cost the payloads: %d %v", code, ft.exportAsk)
	}
}

// deadlineWriter records the write deadline the response asked for.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (d *deadlineWriter) SetWriteDeadline(t time.Time) error { d.deadline = t; return nil }

// A stalled download would hold the only export slot for as long as its connection lives: the response gets a write
// deadline of 60 s, and the slot comes back even when the write fails.
func TestAnExportResponseHasAWriteDeadlineAndGivesTheSlotBack(t *testing.T) {
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	released := false
	before := time.Now()
	if err := (heldExport{release: func() { released = true }}).VisitGetTraceResponse(w); err != nil {
		t.Fatal(err)
	}
	if d := w.deadline.Sub(before); d < 59*time.Second || d > 61*time.Second || !released {
		t.Errorf("deadline in %v, released %v", d, released)
	}
}

// blockingWriter stalls its first Write until released: a download whose client is not reading.
type blockingWriter struct {
	*httptest.ResponseRecorder
	in      chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingWriter) Write(p []byte) (int, error) {
	b.once.Do(func() { close(b.in); <-b.release })
	return b.ResponseRecorder.Write(p)
}

// The export slot is held until the body is written, not until the handler returns: the body is encoded after.
func TestTheExportSlotIsHeldWhileTheBodyIsBeingWritten(t *testing.T) {
	r, ft := traceRig(t)
	ft.stored = []trace.Stored{stored(tsOne, "start", `{}`)}
	tok, _ := r.signIn("dev-one", "developer")
	w := &blockingWriter{ResponseRecorder: httptest.NewRecorder(), in: make(chan struct{}), release: make(chan struct{})}
	hr := httptest.NewRequest("GET", "/api/v1/traces/"+tsOne, nil)
	hr.AddCookie(&http.Cookie{Name: cookieName, Value: tok})
	done := make(chan struct{})
	go func() { defer close(done); r.h.ServeHTTP(w, hr) }()
	<-w.in // the handler has returned its response and the body is being written
	tok2, _ := r.signIn("dev-two", "developer")
	if rec := r.do(req{method: "GET", path: "/api/v1/traces/" + tsOne, token: tok2}); rec.Code != 503 {
		t.Errorf("a second export while the first body is still being written: %d", rec.Code)
	}
	close(w.release)
	<-done
	if code, body := r.getDev("/traces/" + tsOne); code != 200 {
		t.Errorf("after the body: %d %s", code, body)
	}
}
