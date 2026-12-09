package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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

	reconnectMu sync.Mutex // one reconnect at a time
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

// NewHTTP builds a client for a streamable-HTTP MCP endpoint; the bearer header is sent only
// when token is non-empty.
func NewHTTP(url, token string, o HTTPOptions) *HTTPClient {
	hc := &http.Client{}
	if token != "" {
		hc.Transport = bearer{token: token, next: http.DefaultTransport}
	}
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
	c := &HTTPClient{target: target, newTr: tr, o: o}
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
		c.reconnectMu.Lock()
		if !c.isConnected() {
			if err := c.connectN(ctx, 1); err != nil && ctx.Err() == nil {
				slog.Warn("mcp remote still unreachable", "cluster", c.o.Remote, "err", err)
			}
		}
		c.reconnectMu.Unlock()
	}
}

// Connect: a local client tries up to 6 times with 1 s·2^n backoff; a remote one tries once.
func (c *HTTPClient) Connect(ctx context.Context) error {
	n := localAttempts
	if c.o.Remote != "" {
		n = 1
	}
	c.reconnectMu.Lock()
	defer c.reconnectMu.Unlock()
	return c.connectN(ctx, n)
}

func (c *HTTPClient) connectN(ctx context.Context, attempts int) error {
	var err error
	for i := 0; i < attempts; i++ {
		if err = c.dial(ctx); err == nil {
			return nil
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

func (c *HTTPClient) dial(ctx context.Context) error {
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "devops-ai-agent", Version: "1.0.0"}, nil).Connect(ctx, c.newTr(), nil)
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
	defer c.mu.Unlock()
	if c.closed {
		_ = cs.Close()
		return errors.New("mcp client closed")
	}
	if c.session != nil {
		_ = c.session.Close()
	}
	c.session, c.tools, c.connected = cs, tools, true
	slog.Info("mcp connected", "target", c.target, "tools", len(tools))
	return nil
}

func (c *HTTPClient) isConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

func (c *HTTPClient) ListTools(context.Context) ([]llm.ToolDefinition, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tools, nil
}

func (c *HTTPClient) Ping(ctx context.Context) error {
	c.mu.Lock()
	cs := c.session
	c.mu.Unlock()
	if cs == nil {
		return errors.New("mcp not connected")
	}
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := cs.Ping(ctx, nil); err != nil {
		c.mu.Lock()
		c.connected = false
		c.mu.Unlock()
		return err
	}
	return nil
}

// reconnect redials under the reconnect lock; force skips the "already connected" short-circuit.
func (c *HTTPClient) reconnect(ctx context.Context, force bool) error {
	c.reconnectMu.Lock()
	defer c.reconnectMu.Unlock()
	if !force && c.isConnected() {
		return nil // another caller reconnected while we waited
	}
	c.mu.Lock()
	c.connected = false
	c.mu.Unlock()
	return c.connectN(ctx, localAttempts)
}

func (c *HTTPClient) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	if !c.isConnected() {
		slog.Warn("mcp not connected, reconnecting", "target", c.target)
		if err := c.reconnect(ctx, false); err != nil {
			return "", err
		}
	}
	out, err := c.call(ctx, name, args)
	if err == nil || ctx.Err() != nil {
		return out, err
	}
	slog.Warn("mcp tool failed, reconnecting", "tool", name, "err", err)
	if rerr := c.reconnect(ctx, true); rerr != nil {
		return "", fmt.Errorf("MCP tool %q failed (%v) and reconnect failed: %v", name, err, rerr)
	}
	return c.call(ctx, name, args)
}

func (c *HTTPClient) call(ctx context.Context, name string, args map[string]any) (string, error) {
	c.mu.Lock()
	cs := c.session
	c.mu.Unlock()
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
