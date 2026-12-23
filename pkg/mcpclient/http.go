package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/nvlannasik/nightjar/pkg/llm"
)

const (
	localAttempts  = 6 // TS: attempt 0..MAX_RETRIES(5)
	pingTimeout    = 5 * time.Second
	defaultBackoff = time.Second
	defaultTool    = 45 * time.Second
	defaultRetry   = 5 * time.Minute
)

// HTTPOptions tunes a client. Zero values take the TS defaults.
type HTTPOptions struct {
	ToolTimeout time.Duration // default 45 s (MCP_TOOL_TIMEOUT_SECONDS)
	// Remote marks another cluster's server: Connect makes one attempt, then a background
	// loop retries every RetryInterval (default 5 min) while disconnected.
	Remote        string
	RetryInterval time.Duration
	BaseBackoff   time.Duration // local connect backoff base, default 1 s (tests shrink it)
	DialTimeout   time.Duration // bound on one connect attempt, default 10 s
}

// HTTPClient implements Tools over any go-sdk transport (streamable HTTP or stdio).
type HTTPClient struct {
	target string // for logs; never carries the token
	newTr  func() mcp.Transport
	o      HTTPOptions

	mu        sync.Mutex // guards the fields below
	session   *mcp.ClientSession
	tools     []llm.ToolDefinition
	connected bool
	closed    bool

	reconnectMu chan struct{} // one reconnect at a time; a channel so waiting honours ctx
	stop        context.CancelFunc
	wg          sync.WaitGroup
}

type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// unsampledParent sends the traceparent of a call whose parent is valid and NOT sampled (a page read), so the
// server records no root trace of its own. Any other call goes out exactly as before.
type unsampledParent struct{ next http.RoundTripper }

func (u unsampledParent) RoundTrip(r *http.Request) (*http.Response, error) {
	if sc := trace.SpanContextFromContext(r.Context()); sc.IsValid() && !sc.IsSampled() {
		r = r.Clone(r.Context())
		propagation.TraceContext{}.Inject(r.Context(), propagation.HeaderCarrier(r.Header))
	}
	return u.next.RoundTrip(r)
}

// NewHTTP builds a client for a streamable-HTTP MCP endpoint; the bearer header is sent only
// when token is non-empty.
func NewHTTP(url, token string, o HTTPOptions) *HTTPClient {
	var rt http.RoundTripper = unsampledParent{http.DefaultTransport}
	if token != "" {
		rt = bearer{token: token, next: rt}
	}
	hc := &http.Client{Transport: rt}
	return newClient(url, func() mcp.Transport {
		return &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: hc}
	}, o)
}

// NewStdio builds a client that spawns command (MCP_TRANSPORT=stdio).
func NewStdio(command string, args []string, o HTTPOptions) *HTTPClient {
	return newClient(command, func() mcp.Transport {
		return &mcp.CommandTransport{Command: exec.Command(command, args...)}
	}, o)
}

func newClient(target string, tr func() mcp.Transport, o HTTPOptions) *HTTPClient {
	if o.ToolTimeout <= 0 {
		o.ToolTimeout = defaultTool
	}
	if o.RetryInterval <= 0 {
		o.RetryInterval = defaultRetry
	}
	if o.BaseBackoff <= 0 {
		o.BaseBackoff = defaultBackoff
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = 10 * time.Second
	}
	c := &HTTPClient{target: target, newTr: tr, o: o, reconnectMu: make(chan struct{}, 1)}
	if o.Remote != "" {
		var ctx context.Context
		ctx, c.stop = context.WithCancel(context.Background())
		c.wg.Add(1)
		go c.retryLoop(ctx)
	}
	return c
}

func (c *HTTPClient) retryLoop(ctx context.Context) {
	defer c.wg.Done()
	t := time.NewTicker(c.o.RetryInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if c.lock(ctx) != nil {
			return
		}
		if !c.isConnected() {
			if err := c.connectN(ctx, 1); err != nil && ctx.Err() == nil {
				slog.Warn("mcp remote still unreachable", "cluster", c.o.Remote, "err", err)
			}
		}
		c.unlock()
	}
}

// Connect: a local client tries up to 6 times with 1 s·2^n backoff; a remote one tries once.
func (c *HTTPClient) Connect(ctx context.Context) error {
	n := localAttempts
	if c.o.Remote != "" {
		n = 1
	}
	if err := c.lock(ctx); err != nil {
		return err
	}
	defer c.unlock()
	return c.connectN(ctx, n)
}

func (c *HTTPClient) lock(ctx context.Context) error {
	select {
	case c.reconnectMu <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *HTTPClient) unlock() { <-c.reconnectMu }

func (c *HTTPClient) connectN(ctx context.Context, attempts int) error {
	var err error
	for i := 0; i < attempts; i++ {
		if err = c.dial(ctx); err == nil {
			return nil
		}
		if errors.Is(err, errClosed) { // terminal: backing off would only stall the drain
			return err
		}
		if i+1 == attempts {
			break
		}
		d := c.o.BaseBackoff << i
		slog.Warn("mcp connect failed, retrying", "target", c.target, "attempt", i+1, "of", attempts, "in", d, "err", err)
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("MCP connection failed after %d attempts: %w", attempts, err)
}

var errClosed = errors.New("mcp client closed")

func (c *HTTPClient) dial(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.o.DialTimeout) // the session outlives it (see test)
	defer cancel()
	cs, err := c.connectSession(ctx)
	if err != nil {
		return err
	}
	var tools []llm.ToolDefinition
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			_ = cs.Close()
			return err
		}
		schema, _ := json.Marshal(t.InputSchema)
		tools = append(tools, llm.ToolDefinition{Name: t.Name, Description: t.Description, InputSchema: schema})
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = cs.Close()
		return errClosed
	}
	old := c.session
	c.session, c.tools, c.connected = cs, tools, true
	c.mu.Unlock()
	if old != nil {
		_ = old.Close() // outside the lock: a streamable DELETE can take seconds
	}
	slog.Info("mcp connected", "target", c.target, "tools", len(tools))
	return nil
}

// connectSession bounds the SDK's Connect, which does not return on ctx cancel while the server
// is silent; an abandoned attempt closes its session if it ever completes.
func (c *HTTPClient) connectSession(ctx context.Context) (*mcp.ClientSession, error) {
	type res struct {
		cs  *mcp.ClientSession
		err error
	}
	ch := make(chan res, 1)
	go func() {
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "devops-ai-agent", Version: "1.0.0"}, nil).Connect(ctx, c.newTr(), nil)
		ch <- res{cs, err}
	}()
	select {
	case r := <-ch:
		return r.cs, r.err
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.cs != nil {
				_ = r.cs.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

func (c *HTTPClient) isConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

func (c *HTTPClient) ListTools(context.Context) ([]llm.ToolDefinition, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clip(c.tools), nil // a caller's append must copy, never write into our array
}

func (c *HTTPClient) Ping(ctx context.Context) error {
	cs := c.current()
	if cs == nil {
		return errors.New("mcp not connected")
	}
	return c.pingSession(ctx, cs)
}

// pingSession pings cs and marks the client disconnected only if cs is still the current session.
// MCP 2026-07-28 removed ping: go-sdk refuses it locally with MethodNotFound, and the protocol's
// round trip is server/discover, so that error falls through to Discover.
func (c *HTTPClient) pingSession(ctx context.Context, cs *mcp.ClientSession) error {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	err := cs.Ping(ctx, nil)
	var je *jsonrpc.Error
	if errors.As(err, &je) && je.Code == jsonrpc.CodeMethodNotFound {
		_, err = cs.Discover(ctx, nil)
	}
	if err != nil {
		c.mu.Lock()
		if c.session == cs { // a reconnect may already have replaced the session we pinged
			c.connected = false
		}
		c.mu.Unlock()
		return err
	}
	return nil
}

func (c *HTTPClient) current() *mcp.ClientSession {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session
}

// reconnect redials unless another caller already replaced the session `failed` that this
// caller saw break (or connected a missing one); it returns the session to use.
func (c *HTTPClient) reconnect(ctx context.Context, failed *mcp.ClientSession) (*mcp.ClientSession, error) {
	if err := c.lock(ctx); err != nil {
		return nil, err
	}
	defer c.unlock()
	c.mu.Lock()
	if c.connected && c.session != failed {
		cs := c.session
		c.mu.Unlock()
		return cs, nil
	}
	c.connected = false
	c.mu.Unlock()
	if err := c.connectN(ctx, localAttempts); err != nil {
		return nil, err
	}
	return c.current(), nil
}

func (c *HTTPClient) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	cs := c.current()
	if !c.isConnected() {
		slog.Warn("mcp not connected, reconnecting", "target", c.target)
		var err error
		if cs, err = c.reconnect(ctx, cs); err != nil {
			return "", err
		}
	}
	out, err := c.call(ctx, cs, name, args)
	if err == nil || ctx.Err() != nil {
		return out, err
	}
	slog.Warn("mcp tool failed, reconnecting", "tool", name, "err", err)
	ncs, rerr := c.reconnect(ctx, cs)
	if rerr != nil {
		return "", fmt.Errorf("MCP tool %q failed (%v) and reconnect failed: %v", name, err, rerr)
	}
	return c.call(ctx, ncs, name, args)
}

func (c *HTTPClient) call(ctx context.Context, cs *mcp.ClientSession, name string, args map[string]any) (string, error) {
	if cs == nil {
		return "", errors.New("mcp not connected")
	}
	ctx, cancel := context.WithTimeout(ctx, c.o.ToolTimeout)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", err
	}
	parts := make([]string, len(res.Content))
	for i, ct := range res.Content {
		if t, ok := ct.(*mcp.TextContent); ok {
			parts[i] = t.Text
		}
	}
	return strings.Join(parts, "\n"), nil
}

// Close stops the remote retry loop (and waits for it), then closes the session.
func (c *HTTPClient) Close() error {
	c.mu.Lock()
	c.closed, c.connected = true, false
	cs := c.session
	c.session = nil
	c.mu.Unlock()
	if c.stop != nil {
		c.stop()
	}
	c.wg.Wait()
	if cs != nil {
		return cs.Close()
	}
	return nil
}

var _ Tools = (*HTTPClient)(nil)
