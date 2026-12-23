package mcpclient

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/trace"
)

func newMCP() http.Handler {
	s := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	s.AddTool(&mcp.Tool{Name: "echo", Description: "echo", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{
				&mcp.TextContent{Text: "a"}, &mcp.ImageContent{Data: []byte("x"), MIMEType: "image/png"}, &mcp.TextContent{Text: "b"}}}, nil
		})
	s.AddTool(&mcp.Tool{Name: "boom", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "Error: nope"}}}, nil
		})
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
}

// fake is a restartable server on a fixed address, recording the Authorization header.
type fake struct {
	addr string
	srv  *httptest.Server
	auth atomic.Value
	tps  chan string // every request's traceparent header
}

func (f *fake) start(t *testing.T) {
	t.Helper()
	l, err := net.Listen("tcp", f.addr)
	if err != nil {
		t.Fatal(err)
	}
	h := newMCP()
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.auth.Store(r.Header.Get("Authorization"))
		if f.tps != nil {
			f.tps <- r.Header.Get("traceparent")
		}
		h.ServeHTTP(w, r)
	}))
	f.srv.Listener.Close()
	f.srv.Listener = l
	f.srv.Start()
	f.addr = l.Addr().String()
	t.Cleanup(f.stop)
}

func (f *fake) stop() {
	if f.srv != nil {
		f.srv.CloseClientConnections()
		f.srv.Close()
		f.srv = nil
	}
}

func newFake(t *testing.T) *fake {
	f := &fake{addr: "127.0.0.1:0"}
	f.start(t)
	return f
}

var fast = HTTPOptions{BaseBackoff: time.Millisecond}

func connected(t *testing.T, f *fake, token string, o HTTPOptions) *HTTPClient {
	t.Helper()
	c := NewHTTP("http://"+f.addr, token, o)
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestListToolsFromConnectNoRoundTrip(t *testing.T) {
	f := newFake(t)
	c := connected(t, f, "", fast)
	f.stop() // a round trip would now fail
	tools, err := c.ListTools(context.Background())
	if err != nil || len(tools) != 2 || tools[0].Name == "" {
		t.Fatalf("tools=%v err=%v", tools, err)
	}
}

func TestCallToolTextAndError(t *testing.T) {
	c := connected(t, newFake(t), "", fast)
	out, err := c.CallTool(context.Background(), "echo", map[string]any{})
	if err != nil || out != "a\n\nb" { // the image contributes ""
		t.Fatalf("out=%q err=%v", out, err)
	}
	out, err = c.CallTool(context.Background(), "boom", nil)
	if err != nil || out != "Error: nope" {
		t.Fatalf("isError must be the text, nil error: out=%q err=%v", out, err)
	}
}

func TestSessionSurvivesConnectCtxCancel(t *testing.T) {
	f := newFake(t)
	c := NewHTTP("http://"+f.addr, "", fast)
	t.Cleanup(func() { _ = c.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := c.CallTool(context.Background(), "echo", nil); err != nil {
		t.Fatal(err)
	}
}

func TestBearerHeader(t *testing.T) {
	f := newFake(t)
	connected(t, f, "s3cret", fast)
	if got := f.auth.Load(); got != "Bearer s3cret" {
		t.Fatalf("auth=%v", got)
	}
	f2 := newFake(t)
	connected(t, f2, "", fast)
	if got := f2.auth.Load(); got != "" {
		t.Fatalf("no token must send no header, got %v", got)
	}
}

func TestReconnectAndRetryOnce(t *testing.T) {
	f := newFake(t)
	c := connected(t, f, "", fast)
	f.stop()
	f.start(t) // same address, no sessions: the old session id is gone
	out, err := c.CallTool(context.Background(), "echo", nil)
	if err != nil || out != "a\n\nb" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestBothErrorsWhenReconnectFails(t *testing.T) {
	f := newFake(t)
	c := connected(t, f, "tok-123", fast)
	f.stop()
	_, err := c.CallTool(context.Background(), "echo", nil)
	if err == nil || !strings.Contains(err.Error(), `MCP tool "echo" failed (`) ||
		!strings.Contains(err.Error(), ") and reconnect failed: ") {
		t.Fatalf("err=%v", err)
	}
	if strings.Contains(err.Error(), "tok-123") {
		t.Fatal("token leaked")
	}
}

func TestPingFailureMarksDisconnected(t *testing.T) {
	f := newFake(t)
	c := connected(t, f, "", fast)
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.stop()
	if c.Ping(context.Background()) == nil {
		t.Fatal("ping should fail")
	}
	if c.isConnected() {
		t.Fatal("still marked connected")
	}
	f.start(t)
	if _, err := c.CallTool(context.Background(), "echo", nil); err != nil {
		t.Fatalf("next call must reconnect: %v", err)
	}
}

// Port of client-remote.test.ts: a remote that is down at boot fails fast, no tools.
func TestRemoteDownFailsFast(t *testing.T) {
	c := NewHTTP("http://127.0.0.1:9/mcp", "", HTTPOptions{Remote: "stg", RetryInterval: time.Hour})
	t.Cleanup(func() { _ = c.Close() })
	start := time.Now()
	err := c.Connect(context.Background())
	if err == nil || !strings.Contains(err.Error(), "MCP connection failed") {
		t.Fatalf("err=%v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %v", d)
	}
	if tools, _ := c.ListTools(context.Background()); len(tools) != 0 {
		t.Fatalf("tools=%v", tools)
	}
}

func TestRemoteBackgroundRetryConnectsAndStopsOnClose(t *testing.T) {
	f := newFake(t)
	addr := f.addr
	f.stop()
	c := NewHTTP("http://"+addr, "", HTTPOptions{Remote: "stg", RetryInterval: 10 * time.Millisecond})
	if err := c.Connect(context.Background()); err == nil {
		t.Fatal("server is down")
	}
	f.start(t)
	deadline := time.Now().Add(5 * time.Second)
	for !c.isConnected() {
		if time.Now().After(deadline) {
			t.Fatal("background retry never connected")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if tools, _ := c.ListTools(context.Background()); len(tools) != 2 {
		t.Fatalf("tools=%v", tools)
	}
	done := make(chan struct{})
	go func() { _ = c.Close(); close(done) }() // Close waits for the loop to exit
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not stop the retry loop")
	}
}

func TestStdioHelperProcess(t *testing.T) {
	if os.Getenv("MCPCLIENT_HELPER") != "1" {
		t.Skip("helper process")
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "stdio", Version: "1"}, nil)
	s.AddTool(&mcp.Tool{Name: "hi", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hi"}}}, nil
		})
	_ = s.Run(context.Background(), &mcp.StdioTransport{})
	os.Exit(0)
}

func TestStdio(t *testing.T) {
	t.Setenv("MCPCLIENT_HELPER", "1")
	c := NewStdio(os.Args[0], []string{"-test.run=TestStdioHelperProcess"}, fast)
	defer c.Close()
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	out, err := c.CallTool(context.Background(), "hi", nil)
	if err != nil || out != "hi" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestConcurrentCallsAcrossRestart(t *testing.T) {
	f := newFake(t)
	c := connected(t, f, "", fast)
	f.stop()
	f.start(t)
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := c.CallTool(context.Background(), "echo", nil); err != nil || out != "a\n\nb" {
				errs <- fmt.Errorf("out=%q err=%v", out, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestPingOnOldSessionKeepsNewConnected(t *testing.T) {
	f := newFake(t)
	c := connected(t, f, "", fast)
	old := c.current()
	f.stop()
	f.start(t)
	if _, err := c.CallTool(context.Background(), "echo", nil); err != nil { // reconnects
		t.Fatal(err)
	}
	if c.current() == old {
		t.Fatal("expected a new session")
	}
	// a late failure observed on the replaced (closed) session must not flip the new one
	if err := c.pingSession(context.Background(), old); err == nil {
		t.Fatal("ping on the replaced session should fail")
	}
	if !c.isConnected() {
		t.Fatal("old session's failure marked the new session disconnected")
	}
}

func TestListToolsHasNoSpareCapacity(t *testing.T) {
	f := newFake(t)
	c := connected(t, f, "", fast)
	a, _ := c.ListTools(context.Background())
	if cap(a) != len(a) { // spare capacity lets a caller's append write into our array
		t.Fatalf("len=%d cap=%d", len(a), cap(a))
	}
}

func TestCallToolAfterCloseFailsAtOnce(t *testing.T) {
	f := newFake(t)
	c := connected(t, f, "", HTTPOptions{BaseBackoff: 300 * time.Millisecond})
	_ = c.Close()
	start := time.Now()
	if _, err := c.CallTool(context.Background(), "echo", nil); err == nil {
		t.Fatal("CallTool after Close succeeded")
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("closed client backed off for %v", d)
	}
}

func TestCloseDuringBackgroundRetry(t *testing.T) {
	// a black-holed address would hang; a listener that never answers does the same
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c := NewHTTP("http://"+l.Addr().String(), "", HTTPOptions{Remote: "stg", RetryInterval: 5 * time.Millisecond, DialTimeout: time.Minute})
	time.Sleep(50 * time.Millisecond) // the loop is now stuck inside a dial
	done := make(chan struct{})
	go func() { _ = c.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close hung behind an in-flight dial")
	}
}

func TestCallToolHonoursCtxWhileReconnectBusy(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0") // accepts, never answers
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c := NewHTTP("http://"+l.Addr().String(), "", HTTPOptions{DialTimeout: time.Minute})
	c.reconnectMu <- struct{}{} // another caller is mid-reconnect
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.CallTool(ctx, "echo", nil); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
}

// statelessServer mirrors internal/mcpserver/transport/http.go's production options; the client
// negotiates MCP 2026-07-28 against it, where ping no longer exists.
func statelessServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func TestPingOnNewProtocolUsesDiscover(t *testing.T) {
	srv := statelessServer(t)
	c := NewHTTP(srv.URL, "", HTTPOptions{})
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v := c.current().InitializeResult().ProtocolVersion; v < "2026-07-28" {
		t.Fatalf("test needs the new protocol, negotiated %s", v)
	}
	for i := range 2 {
		if err := c.Ping(context.Background()); err != nil {
			t.Fatalf("ping %d: %v", i, err)
		}
		if !c.isConnected() {
			t.Fatalf("ping %d left the client disconnected", i)
		}
	}
}

// The stateful server above (newMCP) negotiates the legacy protocol: Ping must keep using ping.
func TestPingOnLegacyProtocolStillPings(t *testing.T) {
	c := connected(t, newFake(t), "", fast)
	if v := c.current().InitializeResult().ProtocolVersion; v >= "2026-07-28" {
		t.Skipf("stateful server negotiated %s, not a legacy session", v)
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A call made under a parent that is valid and NOT sampled carries its traceparent (flag 00), so the server records
// no root trace of its own; a sampled or absent parent changes nothing on the wire.
func TestTraceparentOnlyForUnsampledParent(t *testing.T) {
	f := &fake{addr: "127.0.0.1:0", tps: make(chan string, 64)}
	f.start(t)
	c := connected(t, f, "", fast)
	sc := func(flags trace.TraceFlags) context.Context {
		return trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: flags}))
	}
	for name, tc := range map[string]struct {
		ctx  context.Context
		want string
	}{
		"unsampled": {sc(0), "00-01000000000000000000000000000000-0200000000000000-00"},
		"sampled":   {sc(trace.FlagsSampled), ""},
		"no span":   {context.Background(), ""},
	} {
		for len(f.tps) > 0 {
			<-f.tps
		}
		if _, err := c.CallTool(tc.ctx, "echo", map[string]any{}); err != nil {
			t.Fatal(name, err)
		}
		got := ""
		for len(f.tps) > 0 {
			if v := <-f.tps; v != "" {
				got = v
			}
		}
		if got != tc.want {
			t.Errorf("%s: traceparent %q, want %q", name, got, tc.want)
		}
	}
}
