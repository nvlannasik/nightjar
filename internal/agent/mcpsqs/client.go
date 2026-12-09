// Package mcpsqs is the agent's MCP backend for a cluster that takes no inbound traffic: tool
// calls go out as SQS messages and the answer comes back on the shared response queue (TS
// SqsMCPClient, spec 2026-10-15-multi-cluster-sqs-bridge-design §3).
package mcpsqs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsmcp"
	"github.com/nvlannasik/nightjar/pkg/llm"
	"github.com/nvlannasik/nightjar/pkg/logger"
	"github.com/nvlannasik/nightjar/pkg/mcpclient"
	"github.com/nvlannasik/nightjar/pkg/sqsrpc"
)

// Options are the TS defaults when zero.
type Options struct {
	ListTimeout time.Duration // 15 s
	Refresh     time.Duration // 5 min
	CallTimeout time.Duration // the MCP tool timeout (45 s)
	Now         func() time.Time
}

var _ mcpclient.Tools = (*Client)(nil)

// Client implements mcpclient.Tools over the bridge.
type Client struct {
	d       *sqsrpc.Dispatcher
	cluster string
	queue   string
	o       Options

	mu     sync.Mutex
	tools  []llm.ToolDefinition
	cancel context.CancelFunc
	done   chan struct{}
}

// NewClient wraps the process's one Dispatcher for one cluster's request queue.
func NewClient(d *sqsrpc.Dispatcher, cluster, requestQueue string, o Options) *Client {
	if o.ListTimeout == 0 {
		o.ListTimeout = 15 * time.Second
	}
	if o.Refresh == 0 {
		o.Refresh = 5 * time.Minute
	}
	if o.CallTimeout == 0 {
		o.CallTimeout = 45 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Client{d: d, cluster: cluster, queue: requestQueue, o: o}
}

// Connect never fails: one unreachable cluster must not stop the agent booting for the others.
func (c *Client) Connect(ctx context.Context) error {
	c.mu.Lock()
	if c.cancel != nil {
		c.mu.Unlock()
		return nil
	}
	loopCtx, cancel := context.WithCancel(context.Background()) // a fresh root: the refresh belongs to no investigation (TS untraced())
	c.cancel, c.done = cancel, make(chan struct{})
	c.mu.Unlock()
	c.refresh(ctx)
	go c.refreshLoop(loopCtx)
	return nil
}

func (c *Client) refreshLoop(ctx context.Context) {
	defer close(c.done)
	t := time.NewTicker(c.o.Refresh)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.refresh(ctx)
		}
	}
}

func (c *Client) refresh(ctx context.Context) {
	log := logger.FromContext(ctx)
	raw, err := c.request(ctx, sqsmcp.OpListTools, "", nil, c.o.ListTimeout)
	var list struct {
		Tools *[]llm.ToolDefinition `json:"tools"`
	}
	if err == nil {
		if err = json.Unmarshal(raw, &list); err == nil && list.Tools == nil {
			err = errors.New("list_tools answered without tools")
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		log.Warn(fmt.Sprintf("[mcp-sqs] %s unreachable, keeping %d known tool(s)", c.cluster, len(c.tools)), "err", err)
		return
	}
	c.tools = *list.Tools
	log.Info(fmt.Sprintf("[mcp-sqs] %s: %d tools", c.cluster, len(c.tools)))
}

func (c *Client) request(ctx context.Context, op, tool string, args map[string]any, timeout time.Duration) (json.RawMessage, error) {
	trace := logger.CorrelationID(ctx) // the agent's Slack threadId: one grep joins agent, bridge and thread
	build := func(id string) any {
		return sqsmcp.Request{
			RequestID: id, Op: op, Tool: tool, Args: args, TraceID: trace,
			Deadline: float64(c.o.Now().Add(timeout).UnixMilli()),
		}
	}
	return c.d.Request(ctx, c.queue, build, timeout, c.cluster)
}

// ListTools returns the cached list, no round trip.
func (c *Client) ListTools(context.Context) ([]llm.ToolDefinition, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clip(c.tools), nil // a caller's append must copy, never write into our array
}

// CallTool NEVER retries: over SQS a retry is a second requestId, so a write whose reply was
// lost would run twice. The model may call again; that is a decision the trace records.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	raw, err := c.request(ctx, sqsmcp.OpCallTool, name, args, c.o.CallTimeout)
	if err != nil {
		return "", err
	}
	var res struct {
		Content *string `json:"content"`
	}
	if json.Unmarshal(raw, &res) != nil || res.Content == nil {
		return "", fmt.Errorf("bridge %s answered call_tool without content", c.cluster)
	}
	return *res.Content, nil // isError is text, as MCPClient returns it
}

// Ping is nil: readiness never waits on a remote cluster (TS BridgeTools has no ping).
func (*Client) Ping(context.Context) error { return nil }

// Close stops the refresh loop. The shared Dispatcher belongs to the process.
func (c *Client) Close() error {
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.cancel = nil // a later Connect re-arms the refresh, as TS
	c.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	return nil
}
