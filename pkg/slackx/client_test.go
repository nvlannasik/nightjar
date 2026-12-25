package slackx

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// slackAPI fakes the Slack Web API: it records each call's method and raw body and answers from a map.
// formOnly are the methods this client sends form-encoded: conversations.replies and users.info, whose
// Slack reference lists only application/x-www-form-urlencoded, and the scalar-argument methods it sends
// form-encoded by choice (form is documented for them, so nothing relies on JSON); the fake refuses JSON
// on all of them. jsonOnly are the ones that carry blocks and are sent as JSON. A method in neither table
// fails the test: a new method must state its encoding here before it can pass.
var (
	formOnly = map[string]bool{"conversations.replies": true, "users.info": true, "chat.delete": true, "reactions.add": true,
		"files.getUploadURLExternal": true, "files.completeUploadExternal": true}
	jsonOnly = map[string]bool{"chat.postMessage": true, "chat.update": true, "chat.postEphemeral": true}
	// notWebAPI are not Web API methods with arguments: the upload PUT carries raw bytes, and
	// apps.connections.open takes none (the app token rides the header), so its encoding is slack-go's.
	notWebAPI = map[string]bool{"upload": true, "apps.connections.open": true}
)

type slackAPI struct {
	retryAfter string // the Retry-After header of a 429 ("" = none)
	mu         sync.Mutex
	calls      []struct{ Method, Body, Type string }
	reply      map[string]func(n int, body string) (int, string)
	hits       map[string]int
	srv        *httptest.Server
}

func newAPI(t *testing.T) *slackAPI {
	t.Helper()
	a := &slackAPI{reply: map[string]func(int, string) (int, string){}, hits: map[string]int{}}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		m := strings.TrimPrefix(r.URL.Path, "/api/")
		if r.Header.Get("Authorization") != "Bearer xoxb-test" && !strings.HasPrefix(m, "upload") && m != "apps.connections.open" {
			t.Errorf("%s: authorization %q", m, r.Header.Get("Authorization"))
		}
		ctype := r.Header.Get("Content-Type")
		if formOnly[m] {
			// Slack ignores JSON arguments on a method whose reference page does not list application/json: it
			// answers as if none were sent. The fake does the same, and says so.
			if !strings.HasPrefix(ctype, "application/x-www-form-urlencoded") {
				t.Errorf("%s is form-only on Slack but was sent as %q", m, ctype)
				w.WriteHeader(200)
				_, _ = w.Write([]byte(`{"ok":false,"error":"invalid_arguments"}`))
				return
			}
			v, _ := url.ParseQuery(string(b))
			flat := map[string]string{}
			for k := range v {
				flat[k] = v.Get(k)
			}
			b, _ = json.Marshal(flat) // the handlers and tests below read the arguments as a map
		} else if strings.HasPrefix(ctype, "application/x-www-form-urlencoded") && jsonOnly[m] {
			t.Errorf("%s carries blocks and must be JSON, got %q", m, ctype)
		} else if !jsonOnly[m] && !notWebAPI[m] {
			t.Errorf("%s is in neither encoding table: say how Slack takes it before using it", m)
		}
		a.mu.Lock()
		a.calls = append(a.calls, struct{ Method, Body, Type string }{m, string(b), ctype})
		a.hits[m]++
		n := a.hits[m]
		f := a.reply[m]
		a.mu.Unlock()
		code, out := http.StatusOK, `{"ok":true}`
		if f != nil {
			code, out = f(n, string(b))
		}
		if code == http.StatusTooManyRequests && a.retryAfter != "" {
			w.Header().Set("Retry-After", a.retryAfter)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(out))
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *slackAPI) client(timeout time.Duration) *Client {
	return NewClient(Options{BotToken: "xoxb-test", AppToken: "xapp-test", APIURL: a.srv.URL + "/api", Timeout: timeout})
}

func (a *slackAPI) last(t *testing.T, method string) map[string]any {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := len(a.calls) - 1; i >= 0; i-- {
		if a.calls[i].Method == method {
			var m map[string]any
			if err := json.Unmarshal([]byte(a.calls[i].Body), &m); err != nil {
				t.Fatalf("%s body %q: %v", method, a.calls[i].Body, err)
			}
			return m
		}
	}
	t.Fatalf("no %s call", method)
	return nil
}

func TestPostSendsThreadTextAndUnescapedBlocks(t *testing.T) {
	a := newAPI(t)
	a.reply["chat.postMessage"] = func(int, string) (int, string) { return 200, `{"ok":true,"ts":"1.5"}` }
	blocks := []map[string]any{{"type": "section", "text": map[string]string{"type": "mrkdwn", "text": "a < b && c > d"}}}
	ts, err := a.client(0).Post(context.Background(), Message{Channel: "C1", ThreadTS: "9.9", Text: "t", Blocks: blocks, NoUnfurl: true})
	if err != nil || ts != "1.5" {
		t.Fatalf("ts %q err %v", ts, err)
	}
	a.mu.Lock()
	raw := a.calls[0].Body
	a.mu.Unlock()
	if !strings.Contains(raw, `a < b && c > d`) {
		t.Errorf("blocks were HTML-escaped on the wire: %s", raw)
	}
	m := a.last(t, "chat.postMessage")
	if m["channel"] != "C1" || m["thread_ts"] != "9.9" || m["text"] != "t" || m["unfurl_links"] != false {
		t.Errorf("body %v", m)
	}
	if _, has := m["unfurl_media"]; has {
		t.Error("TS sets unfurl_links only")
	}
	// A message that is not the digest leaves unfurling to Slack's default.
	if _, err := a.client(0).Post(context.Background(), Message{Channel: "C1", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if m := a.last(t, "chat.postMessage"); m["unfurl_links"] != nil || m["thread_ts"] != nil || m["blocks"] != nil {
		t.Errorf("default post carries extras: %v", m)
	}
}

func TestUpdateDeleteEphemeralReact(t *testing.T) {
	a := newAPI(t)
	c := a.client(0)
	ctx := context.Background()
	if err := c.Update(ctx, Message{Channel: "C1", TS: "1.1", ThreadTS: "ignored", Text: "u"}); err != nil {
		t.Fatal(err)
	}
	if m := a.last(t, "chat.update"); m["ts"] != "1.1" || m["thread_ts"] != nil {
		t.Errorf("update %v", m)
	}
	if err := c.Delete(ctx, "C1", "1.1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Ephemeral(ctx, Message{Channel: "C1", User: "U1", ThreadTS: "0.9", Text: "e"}); err != nil {
		t.Fatal(err)
	}
	if m := a.last(t, "chat.postEphemeral"); m["user"] != "U1" || m["thread_ts"] != "0.9" {
		t.Errorf("ephemeral %v", m)
	}
	a.reply["reactions.add"] = func(int, string) (int, string) { return 200, `{"ok":false,"error":"already_reacted"}` }
	if err := c.React(ctx, "C1", "1.1", "eyes"); err != nil {
		t.Errorf("an emoji already on the message is not a failure: %v", err)
	}
}

func TestSlackRefusalIsAnErrorWithItsCode(t *testing.T) {
	a := newAPI(t)
	a.reply["chat.postMessage"] = func(int, string) (int, string) { return 200, `{"ok":false,"error":"invalid_blocks"}` }
	_, err := a.client(0).Post(context.Background(), Message{Channel: "C1", Text: "x"})
	if !Is(err, "invalid_blocks") {
		t.Fatalf("err %v", err)
	}
}

func TestRepliesReadsEveryPageUpToTheCeiling(t *testing.T) {
	a := newAPI(t)
	a.reply["conversations.replies"] = func(n int, body string) (int, string) {
		var req map[string]any
		_ = json.Unmarshal([]byte(body), &req)
		if (n == 1) != (req["cursor"] == nil) || req["limit"] != "100" {
			t.Errorf("page %d request %v", n, req)
		}
		return 200, `{"ok":true,"messages":[{"ts":"` + string(rune('0'+n)) + `.0","thread_ts":"1.0","user":"U1","text":"p` + string(rune('0'+n)) + `"}],"response_metadata":{"next_cursor":"c` + string(rune('0'+n)) + `"}}`
	}
	got, err := a.client(0).Replies(context.Background(), "C1", "1.0")
	if err != nil || len(got) != RepliesPages {
		t.Fatalf("got %d replies (want the ceiling %d), err %v", len(got), RepliesPages, err)
	}
	if got[0].Text != "p1" || got[0].ThreadTS != "1.0" || got[0].User != "U1" || got[4].Text != "p5" {
		t.Errorf("replies %+v", got)
	}
	// A last page with no cursor ends the read.
	a.mu.Lock()
	a.hits["conversations.replies"] = 0
	a.reply["conversations.replies"] = func(n int, _ string) (int, string) {
		if n == 1 {
			return 200, `{"ok":true,"messages":[{"ts":"1.0","text":"a","bot_id":"B1"}],"response_metadata":{"next_cursor":"x"}}`
		}
		return 200, `{"ok":true,"messages":[{"ts":"2.0","text":"b"}],"response_metadata":{"next_cursor":""}}`
	}
	a.mu.Unlock()
	got, _ = a.client(0).Replies(context.Background(), "C1", "1.0")
	if len(got) != 2 || got[0].BotID != "B1" {
		t.Errorf("two pages: %+v", got)
	}
}

func TestEveryCallHasItsOwnTimeout(t *testing.T) {
	a := newAPI(t)
	release := make(chan struct{})
	defer close(release)
	a.reply["chat.update"] = func(int, string) (int, string) { <-release; return 200, `{"ok":true}` }
	start := time.Now()
	err := a.client(50*time.Millisecond).Update(context.Background(), Message{Channel: "C1", TS: "1.1", Text: "x"})
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("a hung call must fail at its own deadline: err %v after %v", err, time.Since(start))
	}
}

// A 429 waits what Retry-After says, then the call goes again: two calls, one wait of 1 s. Every method
// goes through it, the read and upload ones included.
func TestRateLimitWaitsRetryAfterThenRetries(t *testing.T) {
	a := newAPI(t)
	a.retryAfter = "1"
	limitedOnce := func(ok string) func(int, string) (int, string) {
		return func(n int, _ string) (int, string) {
			if n == 1 {
				return 429, `{"ok":false,"error":"ratelimited"}`
			}
			return 200, ok
		}
	}
	a.reply["chat.postMessage"] = limitedOnce(`{"ok":true,"ts":"7.7"}`)
	a.reply["files.getUploadURLExternal"] = limitedOnce(`{"ok":true,"upload_url":"` + a.srv.URL + `/api/upload","file_id":"F1"}`)
	c := a.client(0)
	var slept []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	ts, err := c.Post(context.Background(), Message{Channel: "C1", Text: "x"})
	if err != nil || ts != "7.7" {
		t.Fatalf("ts %q err %v", ts, err)
	}
	if err := c.Upload(context.Background(), File{Channel: "C1", Filename: "a", Content: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.hits["chat.postMessage"] != 2 || a.hits["files.getUploadURLExternal"] != 2 || len(slept) != 2 || slept[0] != time.Second || slept[1] != time.Second {
		t.Errorf("post hits %d, upload-url hits %d, waits %v", a.hits["chat.postMessage"], a.hits["files.getUploadURLExternal"], slept)
	}
}

// The ✅'s target is one message in one call (TS limit:1), never the thread's pages.
func TestMessageIsOneCallOfOne(t *testing.T) {
	a := newAPI(t)
	a.reply["conversations.replies"] = func(_ int, body string) (int, string) {
		var req map[string]any
		_ = json.Unmarshal([]byte(body), &req)
		if req["limit"] != "1" || req["ts"] != "1.2" || req["cursor"] != nil {
			t.Errorf("request %v", req)
		}
		return 200, `{"ok":true,"messages":[{"ts":"1.2","thread_ts":"1.0","user":"U1","text":"r"}],"response_metadata":{"next_cursor":"more"}}`
	}
	m, err := a.client(0).Message(context.Background(), "C1", "1.2")
	if err != nil || m.ThreadTS != "1.0" || m.TS != "1.2" {
		t.Fatalf("message %+v err %v", m, err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.hits["conversations.replies"] != 1 {
		t.Errorf("calls %d", a.hits["conversations.replies"])
	}
}

func TestUserInfo(t *testing.T) {
	a := newAPI(t)
	a.reply["users.info"] = func(int, string) (int, string) {
		return 200, `{"ok":true,"user":{"id":"U1","name":"n","real_name":"Top","deleted":true,"profile":{"real_name":"Prof","display_name":"disp","title":"SRE"}}}`
	}
	u, err := a.client(0).UserInfo(context.Background(), "U1")
	if err != nil || u != (User{ID: "U1", Name: "n", RealName: "Prof", DisplayName: "disp", Title: "SRE", Deleted: true}) {
		t.Errorf("user %+v err %v", u, err)
	}
}

func TestUploadRunsTheExternalFlow(t *testing.T) {
	a := newAPI(t)
	a.reply["files.getUploadURLExternal"] = func(int, string) (int, string) {
		return 200, `{"ok":true,"upload_url":"` + a.srv.URL + `/api/upload","file_id":"F1"}`
	}
	if err := a.client(0).Upload(context.Background(), File{Channel: "C1", ThreadTS: "9.9", Filename: "a.txt", Content: []byte("hello"), InitialComment: "c"}); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var methods []string
	for _, c := range a.calls {
		methods = append(methods, c.Method)
	}
	if strings.Join(methods, ",") != "files.getUploadURLExternal,upload,files.completeUploadExternal" {
		t.Fatalf("flow %v", methods)
	}
	if a.calls[1].Body != "hello" || !strings.Contains(a.calls[2].Body, `"thread_ts":"9.9"`) || !strings.Contains(a.calls[2].Body, `"channel_id":"C1"`) {
		t.Errorf("upload %q / %q", a.calls[1].Body, a.calls[2].Body)
	}
}

// The pre-signed upload URL is a short-lived credential: it must not reach an error string.
func TestUploadErrorsNeverCarryThePresignedURL(t *testing.T) {
	a := newAPI(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	_ = l.Close() // nothing listens there now: the dial is refused, no DNS involved
	secret := "http://" + closed + "/upload/SECRET-SIGNATURE-123"
	a.reply["files.getUploadURLExternal"] = func(int, string) (int, string) {
		return 200, `{"ok":true,"upload_url":"` + secret + `","file_id":"F1"}`
	}
	err = a.client(0).Upload(context.Background(), File{Channel: "C1", Filename: "a", Content: []byte("x")})
	if err == nil {
		t.Fatal("an unreachable upload host must fail")
	}
	if strings.Contains(err.Error(), "SECRET-SIGNATURE") || strings.Contains(err.Error(), "/upload/") {
		t.Errorf("the URL is in the error: %v", err)
	}
	// A bad URL fails at request construction, which also quotes it.
	a.reply["files.getUploadURLExternal"] = func(int, string) (int, string) {
		return 200, `{"ok":true,"upload_url":"http://[::1]:namedport/SECRET-SIGNATURE","file_id":"F1"}`
	}
	if err := a.client(0).Upload(context.Background(), File{Channel: "C1", Filename: "a", Content: []byte("x")}); err == nil || strings.Contains(err.Error(), "SECRET-SIGNATURE") {
		t.Errorf("malformed URL error: %v", err)
	}
}

// slack-go's own calls (apps.connections.open) go through the client's HTTPClient: by default it has the
// per-call deadline too, where http.DefaultClient has none.
func TestTheDefaultHTTPClientHasADeadline(t *testing.T) {
	if c := NewClient(Options{BotToken: "x"}); c.o.HTTPClient == nil || c.o.HTTPClient.Timeout != DefaultTimeout {
		t.Fatalf("http client %+v", c.o.HTTPClient)
	}
	if c := NewClient(Options{BotToken: "x", Timeout: time.Second}); c.o.HTTPClient.Timeout != time.Second {
		t.Fatal(c.o.HTTPClient.Timeout)
	}
}

func TestDefaultHTTPClientPingsHTTP2(t *testing.T) {
	tr, ok := NewClient(Options{}).o.HTTPClient.Transport.(*http.Transport)
	if !ok || tr.HTTP2 == nil || tr.HTTP2.SendPingTimeout == 0 || tr.HTTP2.PingTimeout == 0 {
		t.Fatalf("default Slack transport has no HTTP/2 health pings: %#v", tr)
	}
}

// Text from outside Slack must unfurl nothing: unfurl_links alone leaves media (an image link) to unfurl.
func TestNoUnfurlMediaSendsUnfurlMediaFalseAndOnlyThen(t *testing.T) {
	a := newAPI(t)
	a.reply["chat.postMessage"] = func(int, string) (int, string) { return 200, `{"ok":true,"ts":"1.5"}` }
	if _, err := a.client(0).Post(context.Background(), Message{Channel: "C1", Text: "x", NoUnfurl: true, NoUnfurlMedia: true}); err != nil {
		t.Fatal(err)
	}
	if m := a.last(t, "chat.postMessage"); m["unfurl_links"] != false || m["unfurl_media"] != false {
		t.Errorf("body %v", m)
	}
	if _, err := a.client(0).Post(context.Background(), Message{Channel: "C1", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if m := a.last(t, "chat.postMessage"); m["unfurl_media"] != nil {
		t.Errorf("default post carries unfurl_media: %v", m)
	}
}
